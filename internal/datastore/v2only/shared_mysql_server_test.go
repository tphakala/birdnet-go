//go:build integration

package v2only

import (
	"context"
	"database/sql"
	"fmt"
	"net"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"

	mysqldriver "github.com/go-sql-driver/mysql"
	"github.com/stretchr/testify/require"

	"github.com/tphakala/birdnet-go/internal/testutil/containers"
)

// Shared server credentials. The testcontainers MySQL module copies the user's
// password into MYSQL_ROOT_PASSWORD (testcontainers-go modules/mysql v0.45.0,
// mysql.go:29-43), so admin statements log in as root with sharedMySQLPassword.
const (
	sharedMySQLUser     = "testuser"
	sharedMySQLPassword = "testpass"
	// sharedMySQLBootstrapDB is the database the container entrypoint creates.
	// Tests never use it; each gets its own from newSharedMySQLDatabase.
	sharedMySQLBootstrapDB = "v2onlyshared"
	// sharedMySQLDBPrefix names the per-test databases. No underscore: GRANT
	// treats "_" in a database name as a wildcard.
	sharedMySQLDBPrefix = "v2onlyt"
	// sharedMySQLZoneGuardEnv is set only so that t.Setenv makes the test
	// non-parallel. Nothing reads it.
	sharedMySQLZoneGuardEnv = "V2ONLY_SHARED_MYSQL_GLOBAL_TIME_ZONE_GUARD"
)

// sharedMySQL is the one server every MySQL test in this package uses, with a
// database per test from newSharedMySQLDatabase. It starts on first use, so a
// run that selects no MySQL test starts nothing. A failed start fails only the
// test that attempted it; the next MySQL test tries again, so one transient
// start failure does not fail every MySQL test of the process.
//
// GLOBAL server settings (time_zone) are shared by every test, so a test may
// change one only through a helper that restores it when the test ends and
// calls t.Setenv, which keeps the test from running in parallel.
var sharedMySQL struct {
	mu        sync.Mutex
	container *containers.MySQLContainer
	host      string
	port      int
	admin     *sql.DB
}

// sharedMySQLSeq numbers the per-test databases of this process.
var sharedMySQLSeq atomic.Int64

// TestMain stops the shared server, if a test started it, after the last test.
func TestMain(m *testing.M) {
	code := m.Run()
	if sharedMySQL.admin != nil {
		_ = sharedMySQL.admin.Close()
	}
	if sharedMySQL.container != nil {
		if err := sharedMySQL.container.Terminate(context.Background()); err != nil { //nolint:gocritic // TestMain has no test context
			fmt.Fprintf(os.Stderr, "failed to terminate the shared MySQL container: %v\n", err)
		}
	}
	os.Exit(code)
}

// startSharedMySQL starts the shared server and opens the admin pool. The
// caller holds sharedMySQL.mu. On failure it terminates any container it
// started and leaves sharedMySQL unset, so the next call starts afresh.
func startSharedMySQL() error {
	ctx := context.Background() //nolint:gocritic // the server outlives any one test
	c, err := containers.NewMySQLContainer(ctx, &containers.MySQLConfig{
		Database:     sharedMySQLBootstrapDB,
		RootPassword: "test",
		Username:     sharedMySQLUser,
		Password:     sharedMySQLPassword,
		ImageTag:     "8.4",
	})
	if err != nil {
		return err
	}
	host, err := c.GetHost(ctx)
	if err == nil {
		sharedMySQL.port, err = c.GetPort(ctx)
	}
	if err != nil {
		if termErr := c.Terminate(ctx); termErr != nil {
			fmt.Fprintf(os.Stderr, "failed to terminate the MySQL container of a failed start: %v\n", termErr)
		}
		return err
	}
	sharedMySQL.host = host
	admin, err := sql.Open("mysql", sharedMySQLDSN("root", ""))
	if err != nil {
		if termErr := c.Terminate(ctx); termErr != nil {
			fmt.Fprintf(os.Stderr, "failed to terminate the MySQL container of a failed start: %v\n", termErr)
		}
		return err
	}
	sharedMySQL.container = c
	sharedMySQL.admin = admin
	return nil
}

// sharedMySQLDSN returns a DSN for user on the shared server and database.
func sharedMySQLDSN(user, database string) string {
	return (&mysqldriver.Config{
		User:   user,
		Passwd: sharedMySQLPassword,
		Net:    "tcp",
		Addr:   net.JoinHostPort(sharedMySQL.host, strconv.Itoa(sharedMySQL.port)),
		DBName: database,
		// MariaDB's root account uses mysql_native_password, which the driver
		// only offers when asked.
		AllowNativePasswords: true,
	}).FormatDSN()
}

// startedSharedMySQL skips the test when no container runtime is available and
// otherwise returns once the shared server is up, starting it if no earlier
// test did, and fails the test if it could not start.
func startedSharedMySQL(t *testing.T) {
	t.Helper()
	containers.SkipIfContainerRuntimeUnavailable(t)
	sharedMySQL.mu.Lock()
	defer sharedMySQL.mu.Unlock()
	if sharedMySQL.admin != nil {
		return
	}
	require.NoError(t, startSharedMySQL(), "failed to start the shared MySQL server")
}

// newSharedMySQLDatabase creates an empty database on the shared server, grants
// the test user every privilege on it, and drops it when the test ends. It
// returns the host, port and database name. The create has no IF NOT EXISTS, so
// a name clash fails the test instead of sharing tables between tests.
func newSharedMySQLDatabase(t *testing.T) (host string, port int, database string) {
	t.Helper()
	startedSharedMySQL(t)

	database = sharedMySQLDBPrefix + strconv.FormatInt(sharedMySQLSeq.Add(1), 10)
	ctx := t.Context()
	_, err := sharedMySQL.admin.ExecContext(ctx, "CREATE DATABASE `"+database+"`")
	require.NoError(t, err)
	t.Cleanup(func() {
		// context.Background(), not t.Context(): the test context is canceled
		// just before cleanups run, so reusing it would abort the drop.
		if _, err := sharedMySQL.admin.ExecContext(context.Background(), "DROP DATABASE IF EXISTS `"+database+"`"); err != nil { //nolint:gocritic // cleanup must outlive the test context
			t.Logf("failed to drop database %s: %v", database, err)
		}
	})
	_, err = sharedMySQL.admin.ExecContext(ctx, "GRANT ALL PRIVILEGES ON `"+database+"`.* TO '"+sharedMySQLUser+"'@'%'")
	require.NoError(t, err)
	return sharedMySQL.host, sharedMySQL.port, database
}

// setSharedMySQLGlobalTimeZone sets the shared server's global time_zone and
// restores the previous value when the test ends. It must run before the
// test's pool opens: sessions keep the zone they started with.
func setSharedMySQLGlobalTimeZone(t *testing.T, zone string) {
	t.Helper()
	// The zone is server-wide, so no other test may run while it is set. This
	// call exists only for its side effect: t.Setenv panics when the test or an
	// ancestor is parallel, and makes a later t.Parallel in this test panic
	// (GOROOT src/testing/testing.go, T.Setenv and T.checkParallel, go1.27.5).
	// Parallel top-level tests resume only after every sequential one returned.
	t.Setenv(sharedMySQLZoneGuardEnv, zone)
	startedSharedMySQL(t)

	ctx := t.Context()
	var prev string
	require.NoError(t, sharedMySQL.admin.QueryRowContext(ctx, "SELECT @@GLOBAL.time_zone").Scan(&prev))
	_, err := sharedMySQL.admin.ExecContext(ctx, "SET GLOBAL time_zone = ?", zone)
	require.NoError(t, err, "failed to set the server time zone")
	t.Cleanup(func() {
		if _, err := sharedMySQL.admin.ExecContext(context.Background(), "SET GLOBAL time_zone = ?", prev); err != nil { //nolint:gocritic // cleanup must outlive the test context
			t.Errorf("failed to restore the server time zone %q: %v", prev, err)
		}
	})
}
