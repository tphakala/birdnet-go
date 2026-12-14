package classifier

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Compile-time check that TaxonomyResolver implements NameResolver.
var _ NameResolver = (*TaxonomyResolver)(nil)

const testTaxonomyCSV = `idx,sci_name,com_name,species_code,class_name,common_name_de,common_name_fi,common_name_fr,common_name_zh-CN,common_name_pt_PT
0,Struthio camelus,Common Ostrich,ostric2,Aves,Afrikanischer Strauß,Afrikkanstrutssi,Autruche d'Afrique,鸵鸟,Avestruz-comum
1,Dromaius novaehollandiae,Emu,emu1,Aves,Emu,Emu,Émeu d'Australie,鸸鹋,Emu
2,Apteryx mantelli,North Island Brown Kiwi,nibkiw1,Aves,Nördlicher Streifenkiwi,Pohjanruskokiivi,Kiwi austral,北岛褐几维,Quivi-castanho
3,Tinamus major,Great Tinamou,gretia1,Aves,Großtinamu,Isotinami,Grand Tinamou,大共鸟,Macuco
`

func writeTaxonomyFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "taxonomy.csv")
	require.NoError(t, os.WriteFile(path, []byte(testTaxonomyCSV), 0o644))
	return path
}

func TestTaxonomyResolver_Locales(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		locale string
		// want maps a scientific name to the common name the locale must resolve it to.
		want map[string]string
	}{
		{"english default", "en-uk", map[string]string{
			"Struthio camelus":         "Common Ostrich",
			"Dromaius novaehollandiae": "Emu",
			"Apteryx mantelli":         "North Island Brown Kiwi",
		}},
		{"german", "de", map[string]string{
			"Struthio camelus":         "Afrikanischer Strauß",
			"Dromaius novaehollandiae": "Emu",
			"Tinamus major":            "Großtinamu",
		}},
		{"finnish", "fi", map[string]string{
			"Struthio camelus": "Afrikkanstrutssi",
			"Tinamus major":    "Isotinami",
		}},
		{"chinese", "zh", map[string]string{
			"Struthio camelus":         "鸵鸟",
			"Dromaius novaehollandiae": "鸸鹋",
		}},
		{"portuguese (Portugal)", "pt-pt", map[string]string{
			"Struthio camelus": "Avestruz-comum",
			"Apteryx mantelli": "Quivi-castanho",
		}},
		{"unsupported locale falls back to English", "ar", map[string]string{
			"Struthio camelus": "Common Ostrich",
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			path := writeTaxonomyFixture(t)

			resolver, err := NewTaxonomyResolver(path, tt.locale)
			require.NoError(t, err)

			for scientific, want := range tt.want {
				assert.Equal(t, want, resolver.Resolve(scientific, ""), "%s in locale %q", scientific, tt.locale)
			}
		})
	}
}

func TestTaxonomyResolver_CaseInsensitive(t *testing.T) {
	t.Parallel()
	path := writeTaxonomyFixture(t)

	resolver, err := NewTaxonomyResolver(path, "en-uk")
	require.NoError(t, err)

	assert.Equal(t, "Emu", resolver.Resolve("dromaius novaehollandiae", ""))
	assert.Equal(t, "Emu", resolver.Resolve("DROMAIUS NOVAEHOLLANDIAE", ""))
}

func TestTaxonomyResolver_MissingSpecies(t *testing.T) {
	t.Parallel()
	path := writeTaxonomyFixture(t)

	resolver, err := NewTaxonomyResolver(path, "en-uk")
	require.NoError(t, err)

	assert.Empty(t, resolver.Resolve("Nonexistent species", ""))
}

func TestTaxonomyResolver_EmptyCSV(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "empty.csv")
	require.NoError(t, os.WriteFile(path, []byte(""), 0o644))

	resolver, err := NewTaxonomyResolver(path, "en-uk")
	require.NoError(t, err)
	assert.Empty(t, resolver.Resolve("Anything", ""))
}

func TestTaxonomyResolver_NilIndex(t *testing.T) {
	t.Parallel()
	resolver := &TaxonomyResolver{}
	assert.Empty(t, resolver.Resolve("Struthio camelus", ""))
}

func TestTaxonomyResolver_MissingFile(t *testing.T) {
	t.Parallel()
	_, err := NewTaxonomyResolver("/nonexistent/path/taxonomy.csv", "en-uk")
	assert.Error(t, err)
}
