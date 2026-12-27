# BirdNET-Go

BirdNET-Go is an application inspired by BirdNET-Pi and BirdNET Analyzer. It aims to be a high-performance and easy-to-deploy alternative to both of these.

## Powered by BirdNET

BirdNET-Go is an independent project and is not BirdNET. It is powered by [BirdNET](https://birdnet.cornell.edu/) models developed by the [BirdNET team](https://github.com/birdnet-team) at the K. Lisa Yang Center for Conservation Bioacoustics at the Cornell Lab of Ornithology in collaboration with Chemnitz University of Technology.

## BirdNET-Go Features

- Multi-model audio analysis: built-in BirdNET v2.4 plus a variety of audio classifiers available in the in-app model gallery (including BirdNET+ v3.0, Google Perch v2, BattyBirdNET, BSG-BAT, and BirdNET Geomodel v3.0)
- 24/7 real-time analysis of soundcard capture and RTSP / network audio streams
- Real-time analysis output compatible with OBS chat log input for wildlife streams
- BirdWeather API support for real-time analysis
- Analysis output options: SQLite or MySQL/MariaDB database
- Localized species labels, with extensive language support (over 40 languages)
- Runs on Windows, Linux (including Raspberry Pi), and macOS
- Minimal runtime dependencies; release archives bundle the required inference libraries, and the BirdNET v2.4 model is embedded in the executable
- Web dashboard with visualization capabilities
- Weather integration through OpenWeather or Yr.no
- MQTT support for IoT integration
- Advanced audio processing with equalizer filters
- Privacy and dog bark filtering capabilities
- Dynamic threshold adjustment for better detection
- OAuth2 authentication options for security
- Optional privacy-first error tracking and telemetry with Prometheus-compatible endpoint
- Sound level monitoring in 1/3rd octave bands with MQTT/SSE/Prometheus integration and configurable debug logging (supports both sound card and RTSP sources)

## Supported Platforms

BirdNET-Go has been successfully tested on:

- Raspberry Pi 3B+ with 512MB RAM
- Raspberry Pi 4B with 4GB RAM
- Raspberry Pi 5 with 4GB RAM
- Intel NUC running Windows 10
- Intel desktop PC running Windows 11
- Intel MacBook Pro

For 24/7 real-time detection, the Raspberry Pi 3B+ is more than sufficient. It can process 3-second segments in approximately 500ms.

See the [Recommended Hardware](hardware.md) document for detailed recommendations on hardware for optimal performance, especially regarding the web interface and advanced features.

Note: TPU accelerators such as Coral.AI are not supported due to incompatibility with the BirdNET model.

## Installation

### Docker Installation (Recommended for Linux)

The easiest way to install BirdNET-Go on Debian, Ubuntu, or Raspberry Pi OS is using the provided installation script which sets up BirdNET-Go as a Docker container:

```bash
curl -fsSL https://github.com/tphakala/birdnet-go/raw/main/install.sh -o install.sh
bash ./install.sh
```

**Container Registry Options:**

- **GitHub Container Registry (Primary)**: `ghcr.io/tphakala/birdnet-go`
- **Docker Hub (Mirror)**: `tphakala/birdnet-go`

Both registries contain identical images. The installation script uses GitHub Container Registry by default.

The script will:

- Check system prerequisites and install required packages
- Pull the latest BirdNET-Go Docker image from the primary registry
- Guide you through configuration (audio input, location, language, etc.)
- Create a systemd service for automatic start on boot
- Set up directories for configuration and data persistence
- Optionally configure privacy-first error tracking to help improve BirdNET-Go

The installation script includes several features:

- Support for both direct audio capture and RTSP stream sources
- Multiple audio export formats (WAV, FLAC, AAC, MP3, Opus)
- Automatic performance optimization based on detected hardware
- Configuration of web interface security
- Support for over 40 languages for species labels

### Docker Compose Installation

For users who prefer Docker Compose for container management, BirdNET-Go can also be set up using this approach. Docker Compose offers more flexibility and makes it easier to manage container configurations.

Two premade files are available in the repository: [docker-compose.host.yml](https://github.com/tphakala/birdnet-go/blob/main/Docker/docker-compose.host.yml) (host networking, recommended for new installs) and [docker-compose.yml](https://github.com/tphakala/birdnet-go/blob/main/Docker/docker-compose.yml) (bridge networking, remains supported). See [Choosing a Network Mode](docker_compose_guide.md#choosing-a-network-mode). Both files include:

- The BirdNET-Go container configuration with the latest nightly image
- Environment variables for customization (timezone, user permissions, etc.)
- Volume mounts for persistent configuration and data storage
- Device mounts for sound card access
- An optional Cloudflared service (commented out) for secure internet access

See the [Docker Compose Guide](docker_compose_guide.md) for detailed instructions on setting up BirdNET-Go with Docker Compose, including internet access configuration using Cloudflare Tunnel and security options.

### Manual Installation

Pre-compiled BirdNET-Go executables are also available at https://github.com/tphakala/birdnet-go/releases/. To install manually, download and unzip birdnet-go in any directory you wish to run it in, on Windows for example c:\users\username\birdnet-go.

#### External Dependencies

BirdNET-Go has minimal external dependencies, but requires a few specific tools for certain features:

- **TensorFlow Lite C library**: Required for the core audio analysis functionality
- **FFmpeg**: Required for RTSP and other network stream capture. Saved clips in every export format (WAV, FLAC, Opus, AAC and MP3) are encoded natively and do not need FFmpeg. Clip downloads in every format, the denoise, normalize and gain previews, and audible-bats playback are also processed natively. The HLS live stream is now encoded natively and no longer uses FFmpeg. Loudness normalization of saved clips is done natively for every format and no longer needs FFmpeg.

  The HLS live stream is encoded in-process and served from memory, so nothing is written to the HLS directory. Its output sample rate is fixed at 48 kHz, so `webserver.livestream.samplerate` has no effect (a warning is logged if it is set to anything else), and `webserver.livestream.ffmpegloglevel` no longer applies since there is no FFmpeg process to configure.

> **Note**: When using the Docker installation method, all these dependencies are already included in the Docker image, so you don't need to install them separately. This is one of the major advantages of using the Docker-based installation.

For manual installations, you'll need to install these dependencies separately on your system.

#### TensorFlow Lite C and ONNX Runtime libraries

Pre-compiled release archives from the [releases page](https://github.com/tphakala/birdnet-go/releases) already bundle both the TensorFlow Lite C library and the ONNX Runtime library next to the executable (see [Manual Binary Installation](installation.md#manual-binary-installation-all-platforms) and [ONNX Runtime Installation](onnx-runtime-installation.md)).

If you are building from source or installing the TensorFlow Lite C library manually, download it from https://github.com/tphakala/tflite_c/releases and install it in the library path for your system:

- On Linux copy **libtensorflowlite_c.so** to **/usr/local/lib** and run "**sudo ldconfig**"
- On macOS copy **libtensorflowlite_c.dylib** to **/usr/local/lib**
- On Windows copy **tensorflowlite_c.dll** to the BirdNET-Go executable directory or any directory in your system PATH

> **Note**: For optimal performance using the XNNPACK delegate (enabled by default via `usexnnpack: true` in config), ensure you have downloaded version `v2.17.1` or newer of the TensorFlow Lite C library. If a compatible library is not found, BirdNET-Go will fall back to standard CPU processing.

## Configuration

BirdNET-Go accepts several settings from command line but main configuration method is through configuration file which is created when birdnet-go is first run.

### Configuration File Locations

Configuration file location is operating system dependent and there are alternative locations for user preference.

On Linux and macOS:

- Default and primary location: **$HOME/.config/birdnet-go/config.yaml**
- Alternative location (system-wide): **/etc/birdnet-go/config.yaml**

On Windows:

- Default and primary location: **config.yaml** in the birdnet-go.exe installation directory
- Secondary location: **C:\User\username\AppData\Local\birdnet-go\config.yaml**

### Configuration File Format

The configuration file uses the YAML format, which does not recognize tabs as indentation. Below is a comprehensive breakdown of the available configuration options based on the code analysis:

```yaml
# BirdNET-Go configuration
# Paths support environment variables such as $HOME and %appdata%

debug: false # Enable debug messages for troubleshooting

# Main application settings
main:
  name: BirdNET-Go # Name of this node, used to identify the source of notes
  timeas24h: true # true for 24-hour time format, false for 12-hour time format

# Application logging settings
logging:
  default_level: info # Default log level for all modules: debug, info, warn, error
  console:
    enabled: true # Enable console output
    level: info # Log level for console output
  file_output:
    enabled: true # Enable file output
    path: logs/birdnet.log # Path to log file
    level: info # Log level for file output
    max_size: 100 # Maximum size in MB before rotation (0 = disabled)
    max_age: 30 # Maximum age in days to keep rotated logs (0 = no limit)
    max_rotated_files: 10 # Maximum number of rotated log files to keep (0 = no limit)
    compress: false # Compress rotated logs with gzip

# BirdNET model specific settings
birdnet:
  debug: false # Enable debug mode for BirdNET functionality
  sensitivity: 1.0 # Sigmoid sensitivity, 0.1 to 1.5
  threshold: 0.7 # Threshold for prediction confidence to report, 0.0 to 1.0
  overlap: 1.5 # Overlap between chunks, 0.0 to 2.99 (BIRDNET_OVERLAP env var accepts 0.0 to 2.9)
  latitude: 60.1699 # Latitude of recording location for prediction filtering
  longitude: 24.9384 # Longitude of recording location for prediction filtering
  threads: 0 # Number of CPU threads to use (0 = use all available, automatically optimized for P-cores if detected)
  locale: en-us # Language to use for labels
  modelpath: "" # Path to external model file (empty for embedded)
  labelpath: "" # Path to external label file (empty for embedded)
  usexnnpack: true # Use XNNPACK delegate for inference acceleration
  rangefilter:
    debug: false # Enable debug mode for range filter
    model: latest # Range filter model to use: "latest" (V2) or "legacy" (V1). An installed BirdNET Geomodel v3.0 replaces the stock models.
    threshold:
      0.01 # Range filter species occurrence threshold (0.0-1.0)
      # Default (0.01) is recommended for most users
      # Conservative values (0.05-0.1): Fewer species, higher occurrence probability
      # Strict values (0.1-0.3): Only species with strong occurrence probability
      # Very strict values (0.5+): Only the most common species for your area

# Realtime processing settings
realtime:
  interval: 15 # Minimum interval between repeating detections in seconds
  processingtime: false # Report processing time for each prediction

  # Audio settings
  audio:
    sources: [] # Audio capture devices (configured in Settings > Audio)
    ffmpegpath: "" # Path to ffmpeg (runtime value)
    streamtransport: auto # Preferred transport for audio streaming: auto, sse, or ws
    soundlevel:
      enabled: false # Enable sound level monitoring in 1/3rd octave bands
      interval: 10 # Measurement interval in seconds (default: 10)
    export:
      debug: false # Enable audio export debug
      enabled: true # Export audio clips containing identified bird calls
      path: clips/ # Path to audio clip export directory
      type: wav # Audio file type: aac, opus, flac, wav, or mp3 (aac/opus recommended for lossy, flac for post-processing; mp3 discouraged)
      ultrasonictype: flac # Lossless only (flac or wav) for bat/ultrasonic captures above 48 kHz
      bitrate: 96k # Bitrate for lossy audio exports (32k to 320k; Opus caps at 256k)
      retention:
        debug: false # Enable retention debug
        policy: usage # Retention policy: none, age, or usage
        maxage: 30d # Maximum age of audio clips to keep
        maxusage: 80% # Maximum disk usage percentage before cleanup
        minclips: 10 # Minimum number of clips per species to keep
        keepspectrograms: true # Keep spectrograms even when clips are deleted
        checkinterval: 15 # Cleanup check interval in minutes (default: 15)
    equalizer:
      enabled: false # Enable equalizer filters
      filters:
        - type: LowPass # Filter type: LowPass, HighPass, BandPass, etc.
          frequency: 10000 # Filter frequency in Hz
          q: 0.7 # Filter Q factor
          gain: 0 # Filter gain (only for certain types)
          width: 0 # Filter width (only for BandPass and BandReject)
          passes: 1 # Filter passes: 0 or no passes line turns the filter off, each pass adds 12 dB/oct (LowPass, HighPass)

  # Web dashboard settings
  dashboard:
    thumbnails:
      debug: false # Enable debug mode for thumbnails
      summary: true # Show thumbnails on summary table
      recent: true # Show thumbnails on recent table
    summarylimit: 20 # Limit for the number of species shown in the summary table

  # Dynamic threshold adjustment
  dynamicthreshold:
    enabled: true # Enable dynamic threshold adjustment
    debug: false # Enable debug mode for dynamic threshold
    trigger: 0.90 # Trigger threshold for dynamic adjustment
    min: 0.20 # Minimum threshold for dynamic adjustment
    validhours: 24 # Number of hours to consider for dynamic threshold

  # OBS chat log settings
  log:
    enabled: false # Enable OBS chat log
    path: birdnet.txt # Path to OBS chat log

  # BirdWeather API integration
  birdweather:
    enabled: false # Enable BirdWeather uploads
    debug: false # Enable debug mode for BirdWeather API
    id: "00000" # BirdWeather ID / Token
    threshold: 0.9 # Threshold of prediction confidence for uploads
    locationaccuracy: 10 # Accuracy of location in meters
    retrysettings:
      enabled: true # Enable retry mechanism
      maxretries: 3 # Maximum number of retry attempts
      initialdelay: 30 # Initial delay before first retry in seconds
      maxdelay: 600 # Maximum delay between retries in seconds
      backoffmultiplier: 2.0 # Multiplier for exponential backoff

  # Weather integration settings
  weather:
    provider: "yrno" # Weather provider: none, yrno, or openweather
    pollinterval: 30 # Weather data polling interval in minutes
    debug: false # Enable debug mode for weather integration
    openweather:
      enabled: false # Enable OpenWeather integration (legacy setting, use 'provider' above)
      apikey: "" # OpenWeather API key
      endpoint: "https://api.openweathermap.org/data/2.5/weather" # OpenWeather API endpoint
      units: "metric" # Units of measurement: standard, metric, or imperial
      language: "en" # Language code for the response

  # Privacy and filtering settings
  privacyfilter:
    debug: false # Enable debug mode for privacy filter
    enabled: false # Enable privacy filter
    confidence: 0.8 # Confidence threshold for human detection

  dogbarkfilter:
    debug: false # Enable debug mode for dog bark filter
    enabled: false # Enable dog bark filter to prevent misdetections during dog barking
    confidence: 0.8 # Confidence threshold for dog bark detection
    remember: 60 # How long to remember barks for filtering (in seconds)
    species: ["Eurasian Eagle-Owl", "Hooded Crow"] # Species prone to dog bark confusion

  # RTSP and other network audio streams
  rtsp:
    # Each entry needs a name, a url and a type (rtsp, http, hls, rtmp or udp). Optional
    # fields: enabled, transport (tcp or udp), mediaMode, channelMode and gain.
    # A legacy `urls` list in an older config is converted to streams on startup.
    streams: []
    transport: "tcp" # Default transport (tcp or udp) for RTSP and RTMP streams that do not set their own

  # MQTT integration
  mqtt:
    enabled: false # Enable MQTT
    broker: "localhost:1883" # MQTT broker URL (e.g., mqtt://host:port or mqtts://host:port)
    topic: "birdnet/detections" # MQTT topic
    username: "" # MQTT username
    password: "" # MQTT password
    retain: false # Retain messages (useful for Home Assistant)
    retrysettings:
      enabled: true # Enable retry mechanism
      maxretries: 5 # Maximum number of retry attempts
      initialdelay: 30 # Initial delay before first retry in seconds
      maxdelay: 3600 # Maximum delay between retries in seconds
      backoffmultiplier: 2.0 # Multiplier for exponential backoff
      # Retries apply when a publish fails with an error. While the broker connection is down, publishes are skipped:
      # they are not queued or retried, so detections made during an outage are not sent later.

  # Telemetry settings
  telemetry:
    enabled: false # Enable Prometheus compatible telemetry endpoint
    listen: "localhost:9090" # IP address and port to listen on (e.g., 0.0.0.0:9090)

  # Species-specific settings
  species:
    include: [] # Always include these species, bypassing range/occurrence filters
    exclude: [] # Always exclude these species, regardless of confidence
    config: # Per-species configuration overrides
      "European Robin": # Use the exact species name from BirdNET labels
        threshold: 0.75 # Custom confidence threshold for this species
        actions: # List of actions to execute on detection (currently only one action per species supported)
          - type: ExecuteCommand # Action type (only ExecuteCommand supported currently)
            command: "/path/to/notify_script.sh" # Full path to the script/command
            parameters: ["CommonName", "Confidence"] # Parameters to pass to the command
            executedefaults: true # true: run default actions (DB, MQTT, etc.) AND this command. false: run ONLY this command.

  # Species tracking settings (NEW)
  speciesTracking:
    enabled: true # Enable tracking of new species discoveries (default: true)
    newSpeciesWindowDays: 7 # Days to show "New Species" badge after first detection (default: 7)
    syncIntervalMinutes: 60 # How often to sync tracking data with database in minutes (default: 60)

    # Yearly tracking - tracks first arrivals each year, counted from the reset date
    yearlyTracking:
      enabled: true # Enable yearly "New This Year" tracking (default: true)
      resetMonth: 1 # Month when yearly tracking resets (1-12, default: 1 for January)
      resetDay: 1 # Day of month when yearly tracking resets (1-31, default: 1)
      windowDays: 7 # Days to show "New This Year" badge after first yearly detection (default: 7)

    # Seasonal tracking - tracks first arrivals each season
    seasonalTracking:
      enabled: true # Enable seasonal "New This Season" tracking (default: true)
      windowDays: 7 # Days to show "New This Season" badge after first seasonal detection (default: 7)
      # Custom season definitions (optional - auto-adjusts for hemisphere if not specified)
      seasons:
        spring:
          startMonth: 3 # March (Northern Hemisphere default)
          startDay: 20 # Spring equinox
        summer:
          startMonth: 6 # June
          startDay: 21 # Summer solstice
        fall:
          startMonth: 9 # September
          startDay: 22 # Fall equinox
        winter:
          startMonth: 12 # December
          startDay: 21 # Winter solstice

# Web server settings
webserver:
  debug: false # Enable debug mode for web server
  enabled: true # Enable web server
  port: "8080" # Port for web server

# Security settings
security:
  debug: false # Enable debug mode for security features
  host:
    "" # Primary hostname used for TLS certificates, OAuth redirect URLs, and notification links
    # Set this to your public hostname when using a reverse proxy (e.g., "birdnet.home.arpa")
    # Can also be set via BIRDNET_HOST environment variable
    # Falls back to "localhost" if not configured (works for direct access only)
  tlsMode: "" # TLS mode: "" (none), "autotls" (Let's Encrypt), "manual", or "selfsigned" (replaces deprecated autotls boolean)
  redirecttohttps: false # Redirect HTTP to HTTPS (when TLS is enabled)
  allowsubnetbypass:
    enabled: false # Enable subnet bypass for authentication
    subnet: "192.168.1.0/24" # Subnet to bypass authentication
  basicauth:
    enabled: false # Enable password authentication
    password: "" # Password for admin interface
    clientid: "" # Client ID for OAuth2
    clientsecret: "" # Client secret for OAuth2
    redirecturi: "" # Redirect URI for OAuth2
    authcodeexp: 10m # Duration for authorization code
    accesstokenexp: 1h # No longer sets how long a browser stays signed in
  # Preferred format for OAuth2 / OIDC providers (Google, GitHub, Microsoft, generic OIDC):
  oauthProviders: []
  # Legacy flat OAuth keys (migrated only when oauthProviders is empty; ignored afterward):
  googleauth:
    enabled: false # Enable Google OAuth2
    clientid: "" # Google client ID
    clientsecret: "" # Google client secret
    redirecturi: "" # Google redirect URI
    userid: "" # Valid Google user ID
  githubauth:
    enabled: false # Enable GitHub OAuth2
    clientid: "" # GitHub client ID
    clientsecret: "" # GitHub client secret
    redirecturi: "" # GitHub redirect URI
    userid: "" # Valid GitHub user ID
  sessionsecret: "" # Secret for session cookie

# Output settings
# Error tracking and telemetry (optional)
sentry:
  enabled: false # true to enable privacy-first error tracking (opt-in)

output:
  # SQLite database output settings
  sqlite:
    enabled: true # Enable SQLite output
    path: birdnet.db # Path to SQLite database

  # MySQL or MariaDB database output settings
  mysql:
    enabled: false # Enable MySQL or MariaDB output
    username: birdnet # MySQL database username
    password: secret # MySQL database user password
    database: birdnet # MySQL database name
    host: localhost # MySQL database host
    port: 3306 # MySQL database port
```

MySQL and MariaDB are supported only in the LTS releases BirdNET-Go is tested
with: MySQL 8.4 and 9.7, and MariaDB 10.11, 11.4, 11.8 or 12.3. MySQL Innovation
releases (such as 9.0 to 9.6), MariaDB rolling releases and older releases such
as MySQL 5.7, MySQL 8.0 and MariaDB 10.6 are not supported. Create the database
with the `utf8mb4` character set (the default on supported releases), for example
`CREATE DATABASE birdnet CHARACTER SET utf8mb4;`.

### Command Line Interface

While the primary configuration is done via `config.yaml`, BirdNET-Go also offers several command-line operations:

```bash
birdnet [command] [flags]
```

**Available Commands:**

- `serve` (alias `realtime`): Starts real-time analysis and the web server using the configuration file.
- `benchmark`: Runs a performance benchmark on the current system.
- `range`: Inspects the range filter for your location and date.
  - `range print`: Shows all species that pass the current threshold for your location and date, with their probability scores.
- `notify`: Tests notification delivery.
- `support`: Diagnostic and support utilities.
  - `support collect`: Generates a support bundle containing logs and configuration (with sensitive data masked) for troubleshooting.
- `authors`: Displays author information.
- `license`: Displays software license information.
- `help`: Shows help for any command.

**Global Flags (can be used with most commands):**

Many configuration options can be overridden via command-line flags (e.g., `--threshold 0.7`, `--locale fr`). Run `birdnet [command] --help` to see all available flags for a specific command. Some common global flags include:

- `-c, --config`: Path to a custom configuration file (overrides default location).
- `-d, --debug`: Enable debug output.
- `-s, --sensitivity`: Set sigmoid sensitivity (0.0 to 1.5).
- `-t, --threshold`: Set confidence threshold (0.1 to 1.0).
- `-j, --threads`: Set number of CPU threads (0 for auto).
- `--locale`: Set language for labels (e.g., `en-us`, `de`).
- `--latitude`, `--longitude`: Set location coordinates.
- `--overlap`: Set analysis overlap (0.0 to 2.9).

#### Using a Custom Configuration File

By default, BirdNET-Go looks for `config.yaml` in the [default configuration locations](#configuration-file-locations) for your operating system. You can override this with the `--config` or `-c` flag to use a configuration file at any path:

```bash
# Use a specific config file
birdnet serve --config /path/to/my-config.yaml

# Short form
birdnet serve -c /path/to/my-config.yaml

# Equals syntax
birdnet serve --config=/path/to/my-config.yaml
```

This is useful for:

- **Running multiple instances** with different configurations (e.g., different audio sources or detection thresholds) on the same host.
- **Container deployments** where the config file is mounted at a non-standard path.
- **Testing** with scenario-specific configurations.

> **Note:** If the specified config file does not exist, BirdNET-Go will exit with an error rather than creating a default configuration at that path.

### Supported Languages for Species Labels

BirdNET-Go supports an extensive list of languages for species labels. This is significantly expanded from what was shown in the original wiki page:

- Afrikaans (af)
- Arabic (ar)
- Bulgarian (bg)
- Catalan (ca)
- Chinese (zh)
- Croatian (hr)
- Czech (cs)
- Danish (da)
- Dutch (nl)
- English (UK) (en-uk)
- English (US) (en-us)
- Estonian (et)
- Finnish (fi)
- French (fr)
- German (de)
- Greek (el)
- Hebrew (he)
- Hungarian (hu)
- Icelandic (is)
- Indonesian (id)
- Italian (it)
- Japanese (ja)
- Korean (ko)
- Latvian (lv)
- Lithuanian (lt)
- Malayalam (ml)
- Norwegian (no)
- Polish (pl)
- Portuguese (pt)
- Portuguese (Brazil) (pt-br)
- Portuguese (Portugal) (pt-pt)
- Romanian (ro)
- Russian (ru)
- Serbian (sr)
- Slovak (sk)
- Slovenian (sl)
- Spanish (es)
- Swedish (sv)
- Thai (th)
- Turkish (tr)
- Ukrainian (uk)

## Troubleshooting

### Docker Installation Troubleshooting

If you're having issues with your Docker-based BirdNET-Go installation, here are some common commands and solutions:

#### Service Management

```bash
# Check service status
sudo systemctl status birdnet-go

# Start the service
sudo systemctl start birdnet-go

# Stop the service
sudo systemctl stop birdnet-go

# Restart the service
sudo systemctl restart birdnet-go

# View logs (most recent entries)
sudo journalctl -u birdnet-go -n 50

# Follow logs in real-time
sudo journalctl -fu birdnet-go
```

#### Common Issues and Solutions

1. **No sound detected**:
   - Check that your user is in the audio group: `groups $USER`
   - Verify audio device is connected and recognized: `arecord -l`
   - Ensure the Docker container has access to audio devices by checking the service file

2. **Web interface not accessible**:
   - Verify the service is running: `sudo systemctl status birdnet-go`
   - Check that port 8080 (or your configured port) is not blocked by a firewall
   - Confirm the port binding in the Docker container: `docker ps | grep birdnet-go`
   - With host networking (Compose, Portainer or `docker run --network host`), `docker ps` shows no port mapping: the app listens on `WEB_PORT` (`BIRDNET_WEBSERVER_PORT`) directly, and the host firewall applies to it. See [Host Networking Notes](docker_compose_guide.md#host-networking-notes)

3. **Container exits immediately after starting**:
   - Check logs for errors: `sudo journalctl -u birdnet-go -n 100`
   - Verify correct volume mappings in the service file
   - Check permissions on the config and data directories

4. **Low detection rate or poor performance**:
   - Verify your latitude/longitude settings are correct in config.yaml
   - Check if audio device is working properly: `arecord -d 5 -f S16_LE -r 48000 test.wav`
   - Adjust sensitivity and threshold settings in the configuration file

5. **'processing time exceeded buffer interval' or 'analysis is not keeping up with incoming audio' warnings:**
   - The first warning means one model's own inference takes longer than its analysis step. The second means audio is being dropped before it is analyzed, often because several models or several audio sources share the CPU. Consider reducing the `birdnet.overlap` value, disabling extra models, or using more powerful hardware.

#### Updating a Docker Installation (`install.sh` method)

If you installed BirdNET-Go using the recommended `install.sh` script, you can update to the latest version by simply re-running the script:

1.  It is **recommended to download a fresh copy** of the script each time, as it may contain improvements:
    ```bash
    curl -fsSL https://github.com/tphakala/birdnet-go/raw/main/install.sh -o install.sh
    ```
2.  Run the downloaded script:
    ```bash
    bash ./install.sh
    ```
3.  The script will detect your installation and offer an "Update" option. Selecting it will stop the service, pull the newest `nightly` image, update the service configuration if needed, and restart BirdNET-Go. Your configuration and data will be preserved.

### Timezone Configuration

BirdNET-Go uses timezone settings to ensure accurate timestamps for bird detections and proper scheduling of features. If you notice timestamp mismatches or scheduling issues, you may need to adjust the timezone configuration.

#### For install.sh Deployments

If you installed BirdNET-Go using the recommended `install.sh` script, the timezone is configured during installation and stored in the systemd service file.

##### Checking Current Timezone

To see what timezone BirdNET-Go is currently using:

```bash
# Check the timezone setting in the systemd service
grep "TZ=" /etc/systemd/system/birdnet-go.service
```

This will show something like: `--env TZ="Europe/Helsinki"`

##### Changing the Timezone

To change the timezone for an existing installation:

1. **Edit the systemd service file:**

   ```bash
   sudo nano /etc/systemd/system/birdnet-go.service
   ```

2. **Find the line containing `--env TZ=` and update it:**

   ```bash
   # Change from:
   --env TZ="Europe/London" \

   # To your desired timezone, for example:
   --env TZ="US/Eastern" \
   ```

3. **Reload systemd and restart the service:**

   ```bash
   sudo systemctl daemon-reload
   sudo systemctl restart birdnet-go
   ```

4. **Verify the change took effect:**
   ```bash
   # Check logs to see timestamps
   sudo journalctl -u birdnet-go -n 20
   ```

##### Common Timezone Examples

- **United States:** `US/Eastern`, `US/Central`, `US/Mountain`, `US/Pacific`
- **Europe:** `Europe/London`, `Europe/Berlin`, `Europe/Paris`, `Europe/Helsinki`
- **Asia:** `Asia/Tokyo`, `Asia/Singapore`, `Asia/Dubai`, `Asia/Kolkata`
- **Australia:** `Australia/Sydney`, `Australia/Melbourne`, `Australia/Perth`
- **Other:** `UTC` (Coordinated Universal Time)

##### Finding Your Timezone

To find the correct timezone string for your location:

```bash
# List all available timezones
timedatectl list-timezones

# Search for a specific country/city
timedatectl list-timezones | grep -i "york"
```

#### For Docker Compose Deployments

If you're using Docker Compose, the timezone is typically set via an environment variable in your `docker-compose.yml` file:

```yaml
services:
  birdnet-go:
    environment:
      - TZ=US/Eastern # Change this to your timezone
```

After updating, restart the container:

```bash
docker-compose down
docker-compose up -d
```

#### For Binary Installations

If you're running BirdNET-Go directly as a binary (not using Docker), it uses the system timezone by default. To override it:

```bash
# Set timezone environment variable before running
TZ="US/Eastern" ./birdnet-go realtime
```

Or add it to your startup script or systemd service file if you've created one manually.

#### Important Notes

> **⚠️ Custom Deployments:** The instructions above apply specifically to installations done via the official `install.sh` script. Custom Docker Compose setups or manual binary deployments may handle timezone configuration differently.

> **💡 System vs Application Timezone:** BirdNET-Go can use a different timezone than your system. This is useful if you want your system in one timezone but want BirdNET-Go to record detections in another (e.g., UTC for standardized scientific data).

> **🔄 After Updates:** When updating BirdNET-Go using the `install.sh` script, your timezone settings are preserved automatically as of recent versions.

#### Troubleshooting Timezone Issues

**Problem:** Bird detections show wrong timestamps

**Solution:** Check that the timezone in the systemd service matches your actual location. The timezone affects both the displayed time and any time-based features.

**Problem:** Scheduled features run at wrong times

**Solution:** Ensure the TZ environment variable is set correctly. Some features like dynamic thresholds or scheduled exports rely on accurate time settings.

**Problem:** Timezone reverts after update

**Solution:** If you're using an older version of the install script, manually re-apply your timezone change after updates. The latest version preserves timezone settings during updates.

### Support Script

For more comprehensive troubleshooting, BirdNET-Go provides a support script that collects diagnostic information while protecting your privacy:

```bash
curl -fsSL https://github.com/tphakala/birdnet-go/raw/main/support.sh -o support.sh
sudo bash ./support.sh
```

The script will:

- Collect system information (hardware, OS, etc.)
- Gather Docker configuration and logs
- Retrieve BirdNET-Go configuration (with sensitive data masked)
- Capture systemd service information
- Collect audio device information
- Create a support bundle for sharing with developers

### Reporting Issues

If you encounter problems that you can't resolve, please open an issue on the GitHub repository:

1. Go to https://github.com/tphakala/birdnet-go/issues
2. Click "New Issue"
3. Fill out the issue template carefully, including:
   - What you expected to happen
   - What actually happened
   - Complete steps to reproduce the issue
   - Relevant logs and configuration details
   - Attach the support bundle generated by the support script if available

Providing detailed information in your issue report will help the developers understand and resolve your problem more quickly.

## BirdNET Detection Pipeline

Understanding how BirdNET-Go processes audio and applies various filters is crucial for optimizing your detection accuracy. The detection process follows a multi-stage pipeline where settings are applied in a specific order of precedence.

### Detection Flow Overview

The detection process follows a multi-stage pipeline where settings are applied in a specific order of precedence:

```mermaid
graph TD
    A[Audio Input] --> B[BirdNET AI Analysis]
    B --> C{Range Filter Check}
    C -->|Species Not Allowed| D[🚫 Discard Detection]
    C -->|Species Allowed| E{Confidence Threshold}
    E -->|Below Threshold| D
    E -->|Above Threshold| F{Deep Detection Check}
    F -->|Insufficient Matches| G[⏳ Hold in Memory]
    F -->|Sufficient Matches| H{Privacy Filter}
    H -->|Human Detected| D
    H -->|No Human| I{Dog Bark Filter}
    I -->|Recent Bark| D
    I -->|No Recent Bark| M{"Model Consensus Filter, if enabled"}
    M -->|Too Few Models Agree| D
    M -->|Enough Models Agree| J[✅ Accept Detection]
    G --> K{Timeout Reached?}
    K -->|No| G
    K -->|Yes| L{Min Detections Met?}
    L -->|No| D
    L -->|Yes| H
```

### Stage 1: Range Filter (Highest Precedence)

The **Range Filter** acts as the primary gatekeeper, determining which species are even possible to detect based on location and time. This stage has the highest precedence and cannot be overridden by confidence settings.

#### Components (in order of precedence):

1. **Always Exclude Species** (Absolute Override)
   - Species in this list are **never** detected, regardless of any other settings
   - Useful for filtering out non-bird sounds (Dog, Siren, Gun) or problematic species
   - Configured via: Settings → Species → "Always Exclude Species"

2. **Always Include Species** (Absolute Override)
   - Species in this list are **always** allowed, bypassing location-based filtering
   - Automatically assigned maximum probability score (1.0)
   - Configured via: Settings → Species → "Always Include Species"

3. **Custom Action Species** (Automatic Include)
   - Species with configured custom actions are automatically included
   - Also assigned maximum probability score (1.0)

4. **Location-Based Filtering**
   - Uses AI model trained on eBird data to determine species probability
   - Considers latitude, longitude, and week of year
   - Filtered by `birdnet.rangefilter.threshold` (default: 0.01)

```yaml
# Range filter configuration
birdnet:
  latitude: 60.1699
  longitude: 24.9384
  rangefilter:
    threshold: 0.01 # Lower = more permissive, higher = more strict
```

### Stage 2: Confidence Threshold

After the range filter allows a species, individual detections must meet confidence requirements.

#### Confidence Sources (in order of precedence):

1. **Custom Species Threshold** (Highest)

   ```yaml
   realtime:
     species:
       config:
         "European Robin":
           threshold: 0.75 # Overrides global threshold
   ```

2. **Dynamic Threshold** (If enabled)
   - Automatically adjusts thresholds based on detection patterns
   - Can lower thresholds for frequently detected species
3. **Global BirdNET Threshold** (Default)
   ```yaml
   birdnet:
     threshold: 0.8 # Default confidence requirement
   ```

### Dynamic Threshold System

The Dynamic Threshold feature intelligently adapts detection sensitivity for individual species based on recent high-confidence detections. This system helps improve detection rates for species that are actively present in your area while maintaining accuracy.

#### How Dynamic Thresholds Work

```mermaid
graph TD
    A[Bird Detection] --> B{Dynamic Threshold<br/>Enabled?}
    B -->|No| C[Use Base Threshold]
    B -->|Yes| D{Species Has<br/>Dynamic Threshold?}

    D -->|No| E[Initialize Dynamic<br/>Threshold for Species]
    D -->|Yes| F{Confidence ><br/>Trigger Value?}

    E --> F

    F -->|Yes| G[High Confidence<br/>Detection!]
    F -->|No| H{Timer Expired?}

    G --> I[Increment<br/>High Conf Count]
    I --> J[Reset Timer<br/>+ValidHours]
    J --> K{Check High<br/>Conf Count}

    K -->|Count = 1| L[Level 1:<br/>Threshold × 0.75]
    K -->|Count = 2| M[Level 2:<br/>Threshold × 0.5]
    K -->|Count ≥ 3| N[Level 3:<br/>Threshold × 0.25]

    H -->|Yes| O[Reset to<br/>Base Threshold]
    H -->|No| P[Keep Current<br/>Threshold]

    L --> Q{Below Min<br/>Threshold?}
    M --> Q
    N --> Q
    O --> R[Apply Threshold]
    P --> R

    Q -->|Yes| S[Use Min<br/>Threshold]
    Q -->|No| T[Use Calculated<br/>Threshold]

    S --> R
    T --> R
    C --> R

    R --> U[Detection Processed<br/>with Final Threshold]
```

#### Configuration

```yaml
realtime:
  dynamicthreshold:
    enabled: true # Enable dynamic threshold adjustment (default: true)
    debug: false # Enable debug logging for threshold changes
    trigger: 0.90 # Confidence level that triggers threshold reduction
    min: 0.20 # Minimum allowed threshold (safety floor)
    validhours: 24 # Hours before threshold resets to base value
```

#### Key Parameters Explained

1. **`trigger`** (default: 0.90)
   - The confidence level that activates dynamic threshold adjustment
   - When a detection exceeds this value, the system starts lowering the threshold for that species
   - Example: With trigger=0.90, only very high-confidence detections (90%+) will activate the dynamic adjustment

2. **`min`** (default: 0.20)
   - The absolute minimum threshold value
   - Prevents the threshold from dropping too low, maintaining detection quality
   - Acts as a safety floor to prevent excessive false positives

3. **`validhours`** (default: 24)
   - Duration (in hours) that the lowered threshold remains active
   - Timer resets with each new high-confidence detection
   - After this period without high-confidence detections, the threshold returns to base value

#### Threshold Adjustment Levels

The system uses a progressive adjustment based on the number of high-confidence detections:

| High Conf Count | Level | Threshold Multiplier | Example (Base: 0.8) |
| --------------- | ----- | -------------------- | ------------------- |
| 0               | 0     | 1.0× (base)          | 0.80                |
| 1               | 1     | 0.75×                | 0.60                |
| 2               | 2     | 0.50×                | 0.40                |
| 3+              | 3     | 0.25×                | 0.20 (min limit)    |

#### Practical Example

Let's walk through a scenario with these settings:

```yaml
birdnet:
  threshold: 0.8 # Base threshold
realtime:
  dynamicthreshold:
    enabled: true
    trigger: 0.9 # High trigger for quality
    min: 0.2 # Safety floor
    validhours: 24 # 24-hour window
```

**Scenario: Great Horned Owl Detection**

1. **Initial State**: Great Horned Owl has no dynamic threshold, uses base 0.8
2. **First Detection**:
   - 19:30 (dusk) - Great Horned Owl detected with 0.93 confidence (exceeds 0.9 trigger)
   - High confidence count: 1
   - New threshold: 0.8 × 0.75 = 0.6
   - Timer set to expire at 19:30 tomorrow
3. **Night Activity**:
   - 21:45 - Great Horned Owl detected with 0.65 confidence (now passes lowered threshold)
   - 23:15 - Another detection with 0.94 confidence
   - High confidence count: 2
   - New threshold: 0.8 × 0.5 = 0.4
   - Timer reset to 23:15 tomorrow
4. **Pre-dawn Activity**:
   - 04:30 - Detection with 0.91 confidence
   - High confidence count: 3
   - Calculated threshold: 0.8 × 0.25 = 0.2
   - Applied threshold: 0.2 (exactly at min limit)
5. **Daytime Silence**:
   - Owls typically inactive during day
   - No detections from 05:00 to 19:00
6. **Reset Scenario**:
   - If no high-confidence detections occur for 24 hours after 04:30
   - Threshold returns to base 0.8
   - Next evening's first call would need 0.8+ confidence again

#### Benefits and Use Cases

1. **Adaptive Sensitivity**: Automatically becomes more sensitive to species that are actively vocalizing in your area
2. **Quality Maintenance**: High trigger values ensure only quality detections influence the system
3. **Temporal Awareness**: Accounts for daily activity patterns with the time-based reset
4. **Species-Specific**: Each species maintains its own dynamic threshold independently
5. **Safety Limits**: Minimum threshold prevents excessive false positives

#### Best Practices

1. **Conservative Trigger**: Set trigger high (0.8-0.95) to ensure only clear detections adjust thresholds
2. **Reasonable Minimum**: Keep min at or above 0.2 to maintain detection quality
3. **Monitor with Debug**: Enable debug mode initially to understand how thresholds change:
   ```yaml
   dynamicthreshold:
     debug: true # Logs threshold changes
   ```
4. **Combine with Deep Detection**: For best results, use with deep detection to filter false positives:
   ```yaml
   birdnet:
     overlap: 2.7 # Deep detection
   realtime:
     dynamicthreshold:
       enabled: true # Adaptive thresholds
   ```

#### Important Notes

- Dynamic thresholds work **after** the range filter - species must pass location filtering first
- Each species threshold is independent - one species' activity doesn't affect others
- The system automatically cleans up stale thresholds to prevent memory bloat
- Custom species thresholds (if configured) take precedence over dynamic adjustments

### Stage 3: Deep Detection (False Positive Filter)

[Deep Detection](#deep-detection) uses overlapping analysis windows and a configurable filter level (`realtime.falsepositivefilter.level`, 0 to 5) to require multiple confirmations of the same species within the pending detection window before accepting it.

#### How It Works:

1. **Detection Holding**: Pending detections are held for `max(0, captureLength - preCaptureLength)` seconds from first detection (12 seconds with the default 15 s clip length and 3 s pre-capture buffer).
2. **Counting Mechanism**: During this holding window, each additional detection of the same species increments the confirmation counter.
3. **Threshold Calculation**: Required confirmations are computed against a 6-second reference vocalization window using the analysis step (`segmentSeconds = max(0.1, 3.0 - overlap)` for 3-second BirdNET clips; models with a different clip length or step derive `segmentSeconds` from their own buffer cadence) and the level's confirmation fraction:

```yaml
birdnet:
  overlap: 2.4 # Minimum overlap for Balanced (level 3)
realtime:
  falsepositivefilter:
    level: 3 # 0=Off, 1=Lenient, 2=Moderate, 3=Balanced, 4=Strict, 5=Maximum
  audio:
    export:
      length: 15 # Audio clip length in seconds
      precapture: 3 # Pre-detection buffer in seconds
```

**Minimum Detections Calculation (3-second BirdNET clips):**

```text
segmentSeconds = max(0.1, 3.0 - overlap)
maxDetections  = 6.0 / segmentSeconds
minDetections  = max(1, ceil(maxDetections * levelThreshold))   # always 1 when level = 0
```

| Level | Name     | Min overlap | Step  | Threshold | Min detections (at min overlap) |
| ----- | -------- | ----------- | ----- | --------- | ------------------------------- |
| 0     | Off      | 0.0         | 3.0 s | 0%        | 1                               |
| 1     | Lenient  | 2.0         | 1.0 s | 20%       | 2                               |
| 2     | Moderate | 2.2         | 0.8 s | 30%       | 3                               |
| 3     | Balanced | 2.4         | 0.6 s | 50%       | 5                               |
| 4     | Strict   | 2.7         | 0.3 s | 60%       | 12                              |
| 5     | Maximum  | 2.8         | 0.2 s | 70%       | 21                              |

Bat models use their own separate `bat.falsepositivefilter.level` setting (0 to 5).

#### Processing Timeline:

1. **0 seconds**: Species detected for first time, detection window timer starts
2. **0 to detectionWindow seconds**: Additional detections increment the counter
3. **detectionWindow seconds**: Decision point reached:
   - **If count >= minDetections**: Detection approved and processed
   - **If count < minDetections**: Detection discarded as a false positive

#### Key Behavior Notes:

- **Configurable holding window**: Duration is `max(0, captureLength - preCaptureLength)` (12 seconds by default)
- **No early approval**: Even if minimum detections are met early, the system waits for the full holding window
- **Quality improvement**: Higher confidence detections within the window replace lower ones
- **Memory efficient**: Only one pending detection per species is held at a time
- **Runtime adaptable**: Changes to filter level, overlap, clip length, or pre-capture saved via the web UI or settings API apply without restarting; `config.yaml` edits take effect after a restart

### Stage 4: Privacy and Behavioral Filters

Final stage filters that can discard detections based on environmental conditions:

#### Privacy Filter

```yaml
realtime:
  privacyfilter:
    enabled: true
    confidence: 0.05 # Sensitivity to human voices
```

- Discards a bird detection when human speech is heard anywhere in its saved clip, including the pre-capture part, and also when speech is heard after the clip while the detection is still waiting. A detection waits until its whole clip has been scanned. Only a detection whose clip is never fully scanned within 30 seconds after the clip end is saved and counted as unscanned
- Protects privacy by preventing recordings during conversations
- Among Perch V2 labels, only voiced human sounds trigger it: speech, conversation, whispering, shouting, singing, laughter, crying and cheering (Perch V2 labels such as `Speech`, `Human_voice`, `Conversation`, `Laughter`, `Singing`), plus the `Homo sapiens` taxon. BirdNET's `Human` classes (`Human vocal`, `Human non-vocal`, `Human whistle`) are matched by prefix and all trigger it. These non-voiced Perch V2 body and action labels do not trigger it: `Cough`, `Sneeze`, `Breathing`, `Respiratory_sounds`, `Sigh`, `Gasp`, `Hands`, `Clapping`, `Applause`, `Finger_snapping`, `Chewing_and_mastication`, `Fart`, `Burping_and_eructation`, `Walk_and_footsteps`, `Run`, `Crowd` and `Human_group_actions`. These are still never saved as bird detections
- When `birdnet.overlap` is above 1.5 (as applied after any cadence cap), a human voice label match is held until a second match from the same audio source arrives within 15 seconds: another label match from any model, or a VAD speech hit. A held match that is not confirmed in time is ignored. At 1.5 or below, and for VAD speech hits on their own, a single match counts

#### Dog Bark Filter

```yaml
realtime:
  dogbarkfilter:
    enabled: true
    confidence: 0.8
    remember: 60 # Seconds to remember bark
    species: ["Eurasian Eagle-Owl", "Hooded Crow"] # Species prone to confusion with barks
```

- **Problem Solved**: The BirdNET AI model frequently confuses dog barks with certain bird calls, especially owl vocalizations (very common: dog bark → Eurasian Eagle-Owl)
- **How It Works**: When BirdNET detects dog barking above the confidence threshold, it temporarily disables detection of species listed in the filter for the specified duration
- **Use Cases**: Prevents false detections during periods of constant dog barking, particularly for species that have acoustic similarities to canine vocalizations
- **Species Selection**: Focus on owl species (especially larger owls) and corvids (crows/ravens) which are most commonly confused with dog barks

#### Model Consensus Filter

```yaml
realtime:
  modelconsensus:
    debug: false # Log each consensus discard at info level
    rules:
      # - minmodels: 2 # Every species: at least 2 agreeing models, 2 to 4
      #   alleligible: false # Require every eligible model instead of minmodels
      - species: ["Fulica atra"] # Scientific names recommended
        models: [perch_v2] # Detections heard only by Perch need a second model
```

- Each rule has `species`, `models`, and, for rules without `models`, `minmodels` and `alleligible`. A detection is checked against every rule that covers its species and is discarded when any of them fails. No rules means the filter is off
- Leaving `species` out, or writing `species: []`, covers every species. An empty `models` list means any model
- A rule without `models` discards a detection unless at least `minmodels` distinct models of its taxon group detected it within the detection window. `alleligible` requires every eligible model to agree, whatever `minmodels` is. Bird and bat models are counted separately, and BirdNET 2.4 and 3.0 count as separate models
- A rule with `models` discards a detection that was heard only by the listed models, when an eligible model outside the list exists. It needs a second model from outside the list. Leave `minmodels` and `alleligible` unset on such a rule
- Model names are the config IDs used in `models.enabled`, such as `perch_v2` or `birdnet`
- A model is eligible only if it can classify the species, is not excluded by the range filter for it, and has scored all the audio the agreeing models heard. A model that is still behind in processing is not counted as eligible until it catches up
- A rule that cannot be satisfied lets the detection pass: a model that was removed, disabled or unloaded, a model that does not analyse the audio source, no eligible model outside the list, and a model name this version does not know (it is kept and ignored) all fail open. A rule with a `minmodels` is also capped at the number of eligible models, so a species that only one model can detect is never blocked
- A model that knows a species but rarely scores it above its threshold blocks it, so start with rules for the species you want to confirm
- List entries are best written as scientific names in `config.yaml`: a common name stops matching after a locale change. The settings API converts the entries it can resolve to scientific names
- With `debug: true`, a discard names the failed rule by its 0-based position in `rules`
- The old `allspecies` and `listedspecies` settings are converted to one rule on first start with this version
- Detections from audio sources that give no capture timestamps are not filtered
- The filter is off by default and has no settings page yet; use `config.yaml` or the settings API

### Setting Precedence Summary

**Highest to Lowest Precedence:**

1. **Always Exclude Species** - Absolute veto power
2. **Always Include Species** - Bypasses all location filtering
3. **Custom Action Species** - Automatically included
4. **Range Filter Threshold** - Location-based species filtering
5. **Custom Species Confidence** - Overrides global threshold
6. **Dynamic Threshold** - Automatic adjustment (if enabled)
7. **Global Confidence Threshold** - Default requirement
8. **Deep Detection Filter** - Requires multiple matches
9. **Privacy Filter** - Environmental safety
10. **Dog Bark Filter** - Behavioral filtering
11. **Model Consensus Filter** - Requires multiple models to agree

### Optimization Tips

#### For Higher Accuracy (Fewer False Positives):

- Increase `birdnet.threshold` (e.g., 0.9)
- Enable deep detection with `overlap: 2.7`
- Use stricter range filter threshold (e.g., 0.05)
- Enable privacy and dog bark filters (especially for owl/crow confusion)

#### For Higher Sensitivity (Catch More Species):

- Lower `birdnet.threshold` (e.g., 0.6)
- Use permissive range filter threshold (0.01)
- Add rare species to "Always Include" list
- Disable behavioral filters in quiet environments

#### For Specific Species:

- Use custom thresholds for problematic species
- Add reliable local species to "Always Include"
- Add problematic non-bird sounds to "Always Exclude"

### Viewing Your Current Configuration

Use these commands to inspect your current detection settings:

```bash
# View species included by range filter
./birdnet-go range print

# View all CLI options
./birdnet-go help

# View range filter specific options
./birdnet-go help range
```

## BirdNET Range Filter

The BirdNET Range Filter is an intelligent location and time-based filtering system that helps improve detection accuracy by limiting species predictions to those likely to occur in your specific location during the current time of year.

### How It Works

#### Model Overview

The range filter uses a separate model trained on [eBird checklist frequency data](https://support.ebird.org/en/support/solutions/articles/48000948655-ebird-glossary#:~:text=frequency%3A%20as%20of%20a%20species,purple%20grid%20on%20species%20maps) to estimate the probability of bird species occurrence based on three factors:

1. **Latitude** - Your geographic latitude coordinate
2. **Longitude** - Your geographic longitude coordinate
3. **Week of Year** - The current week (1-52) to account for seasonal migration patterns

The model analyzes these inputs and assigns each species a probability score from 0.0 to 1.0, representing how likely that species is to occur in your location during that time period.

#### eBird Data Coverage

The range filter model is built using citizen science data from [eBird](https://ebird.org), which means coverage varies by region:

- **Well-represented regions**: North America, South America, Europe, India, Australia
- **Underrepresented regions**: Large parts of Africa and Asia

In areas with limited eBird data, the model uses expert-curated filter data to provide basic species occurrence information.

### Configuration

#### Basic Setup

The range filter is configured in the `birdnet.rangefilter` section of your configuration file:

```yaml
birdnet:
  latitude: 60.1699 # Your location latitude
  longitude: 24.9384 # Your location longitude
  rangefilter:
    debug: false # Enable debug logging
    model: "" # "" for V2 (default), "legacy" for V1; an installed BirdNET Geomodel v3.0 replaces the stock models
    threshold: 0.01 # Species occurrence threshold (0.0-1.0)
```

> **Note**: The configuration uses `birdnet.rangefilter` in YAML, while CLI commands use the `range` group (e.g., `birdnet-go range print`). These refer to the same functionality.

#### Understanding the Threshold Parameter

The `threshold` parameter controls which species are included in analysis based on their occurrence probability. **The default value of 0.01 is recommended for most users and rarely needs to be changed** unless you have very specific requirements.

- **Default (0.01)**: Permissive filtering that works well for most locations and use cases
- **Conservative values (0.05-0.1)**: Include fewer species, only those with higher occurrence probability
- **Strict values (0.1-0.3)**: Include only species with strong occurrence probability
- **Very strict values (0.5+)**: Include only the most common species for your area

**Tip**: If the range filter results don't match your expectations for specific species, you can override them using the **Species Settings** in the web interface (Settings → Species) rather than adjusting the global threshold.

### Configuration Examples

#### Example 1: Default Permissive Filtering

```yaml
rangefilter:
  threshold: 0.01 # Default - good for most users
```

- Includes species with ≥1% occurrence probability
- Captures most potential species including occasional visitors
- Balanced approach suitable for most locations

#### Example 2: Conservative Filtering

```yaml
rangefilter:
  threshold: 0.05
```

- Includes species with ≥5% occurrence probability
- Reduces potential false positives from very unlikely species
- Good balance between coverage and accuracy

#### Example 3: Strict Filtering

```yaml
rangefilter:
  threshold: 0.1
```

- Includes only species with ≥10% occurrence probability
- Reduces false positives from unlikely species
- Good for areas with excellent eBird coverage
- May miss rare but possible species

#### Example 4: Very Strict Filtering

```yaml
rangefilter:
  threshold: 0.3
```

- Includes only species with ≥30% occurrence probability
- Focuses on common resident and seasonal species
- Minimizes false positives
- May miss genuine detections of less common species

### Species Override Management

#### Override Behavior

The range filter works alongside your manual species configuration:

1. **Always Include Species**: Species in this list are **always** included regardless of range filter scores
2. **Always Exclude Species**: Species in this list are **always** excluded regardless of range filter scores
3. **Custom Actions**: Species with configured actions are automatically included with maximum score

#### Managing Species Lists via Web Interface

You can easily manage species overrides through the web dashboard:

- Navigate to **Settings → Species** in the web interface
- **"Always Include Species"** section: Add species that should never be filtered out
- **"Always Exclude Species"** section: Add species that should never be detected
  - Useful for non-bird sounds like "Dog", "Siren", "Gun", "Fireworks"
  - Helpful for consistently problematic species in your area
- Changes are applied immediately without restarting the application

### Inspection and Debugging

#### Viewing Current Filter Results

You can inspect what species are included for your location using the CLI command (run `birdnet-go help range` for more options):

```bash
./birdnet-go range print
```

This displays all species that pass the threshold for your current location and date, showing their probability scores.

#### Range Filter Models

BirdNET-Go supports two range filter model versions:

- **V2 (Default)**: Latest model with improved accuracy
- **V1 (Legacy)**: Original model, use `model: "legacy"` if needed for compatibility, unless the BirdNET Geomodel v3.0 is installed

The V2 model generally provides better predictions and should be used unless you have specific compatibility requirements.

> **Note**: When the BirdNET Geomodel v3.0 is installed, it replaces the V1 and V2 range filter models, including `model: "legacy"` and a `modelpath` that points at a stock MData model file. A `modelpath` to a file with any other name is kept. Installing Perch v2, BirdNET+ v3.0 or the BirdNET v3.0 preview also installs the geomodel.

### Troubleshooting

#### Common Issues and Solutions

**Problem**: Too many false positives

- **Solution**: Increase the `threshold` value (try 0.05 or 0.1)

**Problem**: Missing obvious local species

- **Solution**: Add the species to the "Always Include Species" list via **Settings → Species** in the web interface, or lower the `threshold` value if many species are missing

**Problem**: No location-based filtering occurring

- **Solution**: Verify `latitude` and `longitude` are set correctly (non-zero values)

**Problem**: Seasonal migrants not detected during migration

- **Solution**: Lower the `threshold` temporarily during migration periods, or add specific migrants to the "Always Include Species" list

**Problem**: Non-bird sounds being detected (dogs, sirens, etc.)

- **Solution**: Add these to the "Always Exclude Species" list via **Settings → Species**

## Advanced Features

### Web Dashboard

BirdNET-Go includes a web dashboard that provides visualization and management capabilities. The dashboard features:

- Summary views of detected species
- Recent detections display
- Optional thumbnails for visual identification
- Configurable display limits
- Images are automatically cached in the background to improve loading performance.

### Remote Internet Access

BirdNET-Go can be securely exposed to the internet, allowing you to monitor your birds from anywhere. The **recommended method** is using Cloudflare Tunnel (cloudflared), which provides:

- **Enhanced Security**: No need to open ports on your router/firewall
- **End-to-End Encryption**: All traffic is securely encrypted
- **Performance Benefits**: Static content like spectrograms and audio clips are cached on Cloudflare's global network
- **Simple Setup**: Works with any BirdNET-Go installation method (Docker, Docker Compose, or binary)

For detailed setup instructions and security best practices, see the dedicated [Cloudflare Tunnel Guide](cloudflare_tunnel_guide.md).

> **IMPORTANT SECURITY WARNING**: When exposing BirdNET-Go to the internet, always enable authentication through one of the available methods (Basic Auth, Google OAuth, or GitHub OAuth). Without authentication, anyone with your URL can access your system, delete your data, change settings, and view your location. See the [Authentication section](cloudflare_tunnel_guide.md#enabling-authentication) of the guide for details.

### Weather Integration

The application supports weather data integration from two providers:

- Yr.no (default)
- OpenWeather API (requires API key)

Weather data can be used to correlate bird activity with environmental conditions and is displayed in the dashboard.

### Audio Processing

BirdNET-Go offers advanced audio processing capabilities:

- Support for various audio sources including direct soundcard capture and RTSP streams
- Configurable equalizer with multiple filter types (LowPass, HighPass, BandPass, etc.)
- Native audio clip export in AAC, Opus, FLAC, WAV, and MP3 (with lossless FLAC or WAV for ultrasonic bat recordings; see [Audio Formats](audio-formats.md))
- Retention policies for managing exported audio clips

### Audio Clip Retention

If you enable audio clip exporting (`realtime.audio.export.enabled: true`), BirdNET-Go can automatically manage disk space by deleting older recordings based on configured retention policies. This prevents your disk from filling up over time.

The cleanup task runs periodically to check if clips need to be deleted based on the selected policy. The check interval is configurable to balance between timely cleanup and system resource usage.

Configure these options under `realtime.audio.export.retention` in your `config.yaml`:

- **`policy`**: Sets the retention strategy. Options are:
  - **`usage`** (Default): Deletes the oldest clips _only when_ the disk usage of the partition containing the clips directory exceeds the `maxusage` percentage. This policy tries to keep at least `minclips` per species, deleting the oldest clips first when cleanup is needed.
  - **`age`**: Deletes clips older than the specified `maxage`.
  - **`none`**: No automatic deletion. You are responsible for managing the clip files.
- **`maxage`**: (Used with `policy: age`) Maximum age for clips (e.g., `30d` for 30 days, `7d` for 7 days, `24h` for 24 hours). Clips older than this will be deleted.
- **`maxusage`**: (Used with `policy: usage`) The target maximum disk usage percentage (default: `80%`). Cleanup triggers when usage exceeds this threshold.
- **`minclips`**: (Used with `policy: usage`) The minimum number of clips to keep for each species (default: `10`), even when cleaning up based on disk usage. This ensures you retain at least some recent examples per species.
- **`keepspectrograms`**: Keep rendered spectrogram images when audio clips are evicted (default: `true`).
- **`checkinterval`**: How often to check if cleanup is needed, in minutes (default: `15`). Higher values reduce CPU/IO overhead but may delay cleanup. For usage-based policy, disk usage is checked first before scanning files, so setting this too low won't waste resources when disk usage is below threshold.

### Security Features

The application includes several security options:

- Basic authentication with password protection
- OAuth2 and OpenID Connect (OIDC) authentication (Google, GitHub, Microsoft, and generic OIDC providers; see [Security & Access Control](security.md))
- TLS certificate management (`tlsMode`: Let's Encrypt AutoTLS, manual certificates, or self-signed)
- IP subnet-based authentication bypass for local networks

#### Setting Up OAuth Authentication

BirdNET-Go supports OAuth2 and OpenID Connect authentication (Google, GitHub, Microsoft, and generic OIDC providers) for secure access to your web interface. Configure providers in the web UI under **Settings > Security** or via `security.oauthProviders` in `config.yaml` (see [Security & Access Control](security.md) for OIDC and allowed-user ID guidance). The examples below cover Google and GitHub app registration:

##### Google OAuth Setup

1. **Create a Google Cloud Project**:
   - Go to the [Google Cloud Console](https://console.cloud.google.com/)
   - Create a new project or select an existing one
   - Enable the Google+ API or People API for your project

2. **Configure OAuth Consent Screen**:
   - Navigate to "APIs & Services" → "OAuth consent screen"
   - Choose "External" user type (unless you have a Google Workspace)
   - Fill in the required application information:
     - Application name: `BirdNET-Go`
     - User support email: Your email address
     - Developer contact information: Your email address
   - Add your domain to authorized domains if applicable
   - Save and continue through the scopes and test users sections

3. **Create OAuth Credentials**:
   - Navigate to "APIs & Services" → "Credentials"
   - Click "Create Credentials" → "OAuth client ID"
   - Select "Web application" as the application type
   - Set the name: `BirdNET-Go Web Client`
   - **Authorized redirect URIs**: Add your callback URL:
     - Format: `http://YOUR_HOST:PORT/auth/google/callback`
     - Example: `http://192.168.1.100:8080/auth/google/callback`
     - For internet access: `https://yourdomain.com/auth/google/callback`

4. **Configure BirdNET-Go**:
   - Copy the Client ID and Client Secret from Google
   - In your BirdNET-Go web interface, go to Settings → Security
   - Enable Google OAuth and enter:
     - **Client ID**: Your Google OAuth Client ID
     - **Client Secret**: Your Google OAuth Client Secret
     - **User ID** (optional): Restrict access to specific Google account by entering the user's email address

##### GitHub OAuth Setup

1. **Create a GitHub OAuth App**:
   - Go to GitHub Settings → Developer settings → OAuth Apps
   - Click "New OAuth App"
   - Fill in the application details:
     - **Application name**: `BirdNET-Go`
     - **Homepage URL**: `http://YOUR_HOST:PORT` (your BirdNET-Go URL)
     - **Authorization callback URL**: `http://YOUR_HOST:PORT/auth/github/callback`
       - Example: `http://192.168.1.100:8080/auth/github/callback`
       - For internet access: `https://yourdomain.com/auth/github/callback`
   - Click "Register application"

2. **Generate Client Secret**:
   - After creating the app, click "Generate a new client secret"
   - Copy both the Client ID and Client Secret immediately

3. **Configure BirdNET-Go**:
   - In your BirdNET-Go web interface, go to Settings → Security
   - Enable GitHub OAuth and enter:
     - **Client ID**: Your GitHub OAuth Client ID
     - **Client Secret**: Your GitHub OAuth Client Secret
     - **User ID** (optional): Restrict access to specific GitHub account by entering the username

##### OAuth Configuration Examples

**Configuration file example** (`config.yaml`):

```yaml
security:
  host: "yourdomain.com" # Your domain for HTTPS
  tlsMode: "autotls" # Enable automatic HTTPS certificates via Let's Encrypt

  oauthProviders:
    - provider: google
      enabled: true
      clientId: "123456789-abcdefghijklmnop.apps.googleusercontent.com"
      clientSecret: "GOCSPX-your-secret-key-here"
      userId: "your-google-user-id" # Optional: restrict to specific user ID (preferred over email)

    - provider: github
      enabled: true
      clientId: "Ov23liABCDEFGHIJ1234"
      clientSecret: "your-github-secret-key-here"
      userId: "your-github-user-id" # Optional: restrict to specific user ID
```

OAuth providers are configured in `config.yaml` under `security.oauthProviders` or in the web UI under **Settings > Security** (OAuth provider settings do not have individual environment variables).

##### Important OAuth Notes

- **Callback URLs**: Always use the format `/auth/provider/callback` (e.g., `/auth/google/callback`, `/auth/github/callback`) as shown in the BirdNET-Go settings page
- **HTTPS Requirement**: OAuth providers typically require HTTPS for production use. Enable `tlsMode: "autotls"` or use a reverse proxy with SSL certificates
- **User ID Restrictions**: The optional `userId` field allows you to restrict access to a specific account for enhanced security (prefer provider user IDs over email addresses; see [Security & Access Control](security.md#allowed-users-prefer-user-ids))
- **Local Network**: OAuth authentication works on local networks, but you can also enable subnet bypass for local access without OAuth
- **Multiple Providers**: You can enable both Google and GitHub OAuth simultaneously - users will see both options on the login page

##### Troubleshooting OAuth

**"Invalid redirect URI" errors**:

- Ensure your callback URL in the OAuth app configuration exactly matches the format shown in BirdNET-Go settings
- Check that the protocol (http/https) and port number are correct
- The callback URL should end with `/auth/google/callback` or `/auth/github/callback`

**"Access blocked" errors**:

- For Google OAuth: Ensure your app is verified or add your email to test users
- For GitHub OAuth: Verify the OAuth app is active and the callback URL is correct

**Login button not appearing**:

- Check that OAuth is enabled in BirdNET-Go settings
- Verify your client ID and client secret are correctly configured
- Check the browser console for JavaScript errors

### Filtering Capabilities

BirdNET-Go includes intelligent filtering mechanisms:

- Privacy filter to ignore human voices
- Dog bark filter to prevent misdetections when BirdNET confuses barking with owl/crow calls
- Species-specific inclusion and exclusion lists
- Dynamic threshold adjustment based on detection patterns

### Deep Detection

BirdNET-Go includes a "Deep Detection" (false-positive filter) mechanism designed to improve detection reliability by requiring multiple overlapping confirmations of the same species within the pending detection window.

#### Deep Detection Flow Chart

```mermaid
graph TD
    A[Species Detected<br/>by Model] --> B{First Detection<br/>of This Species?}

    B -->|Yes| C[Start Pending Window<br/>captureLength - preCapture<br/>Count = 1]
    B -->|No| D[Increment Counter<br/>Count = Count + 1]

    C --> E[Continue Listening<br/>for More Audio]
    D --> E

    E --> F{Same Species<br/>Detected Again?}
    F -->|Yes| G[Add to Count]
    F -->|No| H{Window<br/>Elapsed?}

    G --> H
    H -->|No| E
    H -->|Yes| I{Count >= Required<br/>Minimum?}

    I -->|No| J[Rejected<br/>False Positive]
    I -->|Yes| K{Final Safety<br/>Checks Pass?}

    K -->|No| L[Blocked by<br/>Privacy/Dog/Consensus Filter]
    K -->|Yes| M[Detection Approved<br/>Saved to Database]

    J --> N[Log: Not enough matches]
    L --> O[Log: Blocked by filter]
    M --> P[Log: Species confirmed]
```

#### How Deep Detection Works

1. **Increased Analysis Frequency**: Higher `overlap` values reduce the step size between audio analysis windows (for example from 1.5 s down to 200 ms), causing the model to run more frequently.
2. **Pending Detection Window**: Detections are held in memory for `max(0, captureLength - preCaptureLength)` seconds from the first detection (12 seconds with the default 15 s clip length and 3 s pre-capture buffer).
3. **Counting Mechanism**: During the holding window, each additional detection of the same species increments the counter and retains the highest confidence score.
4. **Level-Based Confirmation Threshold**: Required confirmations are computed from `realtime.falsepositivefilter.level` (0 to 5) and the analysis step against a 6-second reference vocalization window (see [Stage 3: Deep Detection (False Positive Filter)](#stage-3-deep-detection-false-positive-filter) for the exact formula and level table).
5. **Decision Point**: When the holding window expires, the detection is either approved (if the confirmation count meets or exceeds the minimum) or discarded as a false positive.

#### Benefits and Use Cases

- **False Positive Reduction**: Eliminates single spurious detections that do not repeat across overlapping windows
- **Lower Threshold Tolerance**: Allows using lower `birdnet.threshold` values while maintaining accuracy
- **Quality Selection**: Keeps the highest confidence detection from the pending window

#### System Requirements

- **CPU Load**: Higher overlap increases inference frequency and CPU load; BirdNET-Go caps the effective overlap if the hardware cannot keep up with the configured cadence
- **Recommended Hardware**: Raspberry Pi 4/5 or more powerful systems
- **Performance Monitoring**: Watch for `processing time exceeded buffer interval` (one model is too slow for its step) and `analysis is not keeping up with incoming audio` (audio is being lost) warnings

#### Configuration

- **Web UI**: Choose a filter level (Off through Maximum) under **Settings > Analysis**; BirdNET-Go sets the matching overlap automatically.
- **Manual Configuration**: Set `realtime.falsepositivefilter.level` (and `birdnet.overlap` if needed) in `config.yaml`:
  ```yaml
  birdnet:
    overlap: 2.4 # Minimum overlap for Balanced (level 3)
  realtime:
    falsepositivefilter:
      level: 3 # 0=Off, 1=Lenient, 2=Moderate, 3=Balanced, 4=Strict, 5=Maximum
  ```
- **Disabling**: Set `realtime.falsepositivefilter.level: 0` for single-detection mode.

#### Reference

[[GitHub Discussion #302](https://github.com/tphakala/birdnet-go/discussions/302)]

### Live Audio Streaming

BirdNET-Go allows you to listen to the live audio feed directly from the web interface. This is useful for monitoring the audio quality, checking microphone placement, or simply listening to the ambient sounds.

- **How to Use:**
  1.  Locate the microphone icon / audio level indicator in the web interface header.
  2.  Click the icon to open the audio source dropdown.
  3.  If you have multiple audio sources configured (e.g., a sound card and RTSP streams), select the source you wish to listen to.
  4.  Click the play icon (▶️) next to the source name.
  5.  Audio playback will begin using your browser's audio capabilities.
  6.  Click the stop icon (⏹️) to end the stream.
- **Technology:** The live stream uses HLS (HTTP Live Streaming) for broad browser compatibility and efficient delivery.
- **Dependency:** This feature is encoded natively in-process and does not require FFmpeg.
- **Server Interaction:** Starting the live stream initiates audio encoding on the server. The stream uses a heartbeat mechanism to stay active while you are listening. Stopping the stream or closing the browser tab/window signals the server to stop the encoding process, conserving server resources.

### Sound Level Monitoring

BirdNET-Go includes an advanced sound level monitoring feature that provides detailed acoustic measurements of your environment in 1/3rd octave bands. This feature is particularly useful for:

- **Environmental noise monitoring**: Track ambient noise levels over time
- **Acoustic habitat assessment**: Understand the soundscape characteristics of your monitoring location
- **IoT integration**: Send detailed sound level data to smart home systems or environmental monitoring platforms
- **Research applications**: Collect standardized acoustic measurements for scientific studies

> **Note**: Sound level calculation supports both sound card and RTSP sources. The monitoring automatically registers processors for all configured audio sources and provides real-time measurements in 1/3rd octave bands.

#### How It Works

The sound level monitoring system:

1. **Analyzes audio in 1/3rd octave bands** following the ISO 266 standard (25 Hz to 20 kHz)
2. **Aggregates measurements over a configurable interval** (default 10 seconds, minimum 5 seconds) to provide stable readings
3. **Calculates min/max/mean values** for each frequency band within the window
4. **Publishes data via multiple channels**: MQTT, SSE, and Prometheus metrics

##### Audio Processing Architecture

Sound level is measured after the source's gain and equalizer settings are applied, so the readings follow the audio the rest of BirdNET-Go sees. With the default settings (no gain, no equalizer) the measurement is of the unmodified signal.

- **Band filters**: One second-order band-pass filter per 1/3rd octave band from the go-audio-dsp `octave` package, tuned to the exact base-10 centre frequency and labelled with the nominal frequency. The filters measure the energy present in each band and do not equalize the audio.
- **Bands**: 30 bands from 25 Hz to 20 kHz at 48 kHz and above. Bands whose upper edge reaches 0.95 of the Nyquist frequency are left out.
- **Unmodified output**: Sound level data is sanitized for JSON compatibility and published without any acoustic modification (internal/analysis/sound_level.go).

#### Configuration

Enable sound level monitoring in your `config.yaml`:

```yaml
realtime:
  audio:
    soundlevel:
      enabled: true # Enable sound level monitoring (default: false)
      interval: 10 # Measurement interval in seconds (default: 10)
      debug: false # Enable debug logging (default: false)
      debug_realtime_logging: false # Enable per-band debug logs for every interval (default: false)
```

> **Note**: Sound level monitoring is disabled by default to avoid performance overhead. Enable it only if you need this functionality.

#### Data Format

Sound level data is published as JSON with the following structure:

```json
{
  "timestamp": "2024-01-15T08:30:45Z",
  "source": "rtsp_65c31a0b",
  "name": "Primary Microphone",
  "duration_seconds": 10,
  "octave_bands": {
    "1.0_kHz": {
      "center_frequency_hz": 1000,
      "min_db": -45.2,
      "max_db": -38.7,
      "mean_db": -42.1
    }
    // ... additional frequency bands ...
  }
}
```

#### Integration Examples

##### MQTT Integration

When MQTT is enabled, sound level data is published to the topic:

```
<base_topic>/soundlevel
```

When Home Assistant discovery is also enabled, each source's data is additionally published to its own topic, which the discovered Sound Level sensor reads:

```
<base_topic>/sources/<source_id>/soundlevel
```

The MQTT message uses a compact JSON format to minimize payload size:

```json
{
  "ts": "2024-01-15T08:30:45Z",
  "node": "Bird Station",
  "src": "rtsp_65c31a0b",
  "nm": "Primary Microphone",
  "dur": 10,
  "b": {
    "25.0_Hz": {
      "f": 25.0,
      "n": -85.2,
      "x": -78.7,
      "m": -82.1
    },
    "31.5_Hz": {
      "f": 31.5,
      "n": -83.5,
      "x": -76.2,
      "m": -80.3
    },
    "40.0_Hz": {
      "f": 40.0,
      "n": -81.7,
      "x": -74.5,
      "m": -78.6
    },
    "50.0_Hz": {
      "f": 50.0,
      "n": -79.8,
      "x": -72.3,
      "m": -76.4
    },
    "63.0_Hz": {
      "f": 63.0,
      "n": -77.6,
      "x": -70.1,
      "m": -74.2
    },
    "80.0_Hz": {
      "f": 80.0,
      "n": -75.3,
      "x": -67.8,
      "m": -71.9
    },
    "100.0_Hz": {
      "f": 100.0,
      "n": -72.9,
      "x": -65.4,
      "m": -69.5
    },
    "125.0_Hz": {
      "f": 125.0,
      "n": -70.4,
      "x": -62.9,
      "m": -67.0
    },
    "160.0_Hz": {
      "f": 160.0,
      "n": -67.8,
      "x": -60.3,
      "m": -64.4
    },
    "200.0_Hz": {
      "f": 200.0,
      "n": -65.1,
      "x": -57.6,
      "m": -61.7
    },
    "250.0_Hz": {
      "f": 250.0,
      "n": -62.3,
      "x": -54.8,
      "m": -58.9
    },
    "315.0_Hz": {
      "f": 315.0,
      "n": -59.4,
      "x": -51.9,
      "m": -56.0
    },
    "400.0_Hz": {
      "f": 400.0,
      "n": -56.4,
      "x": -48.9,
      "m": -53.0
    },
    "500.0_Hz": {
      "f": 500.0,
      "n": -53.3,
      "x": -45.8,
      "m": -49.9
    },
    "630.0_Hz": {
      "f": 630.0,
      "n": -50.1,
      "x": -42.6,
      "m": -46.7
    },
    "800.0_Hz": {
      "f": 800.0,
      "n": -46.8,
      "x": -39.3,
      "m": -43.4
    },
    "1.0_kHz": {
      "f": 1000.0,
      "n": -43.3,
      "x": -35.8,
      "m": -39.9
    },
    "1.2_kHz": {
      "f": 1250.0,
      "n": -39.7,
      "x": -32.2,
      "m": -36.3
    },
    "1.6_kHz": {
      "f": 1600.0,
      "n": -36.0,
      "x": -28.5,
      "m": -32.6
    },
    "2.0_kHz": {
      "f": 2000.0,
      "n": -32.2,
      "x": -24.7,
      "m": -28.8
    },
    "2.5_kHz": {
      "f": 2500.0,
      "n": -28.3,
      "x": -20.8,
      "m": -24.9
    },
    "3.1_kHz": {
      "f": 3150.0,
      "n": -24.2,
      "x": -16.7,
      "m": -20.8
    },
    "4.0_kHz": {
      "f": 4000.0,
      "n": -20.0,
      "x": -12.5,
      "m": -16.6
    },
    "5.0_kHz": {
      "f": 5000.0,
      "n": -15.7,
      "x": -8.2,
      "m": -12.3
    },
    "6.3_kHz": {
      "f": 6300.0,
      "n": -11.2,
      "x": -3.7,
      "m": -7.8
    },
    "8.0_kHz": {
      "f": 8000.0,
      "n": -6.6,
      "x": 0.9,
      "m": -3.2
    },
    "10.0_kHz": {
      "f": 10000.0,
      "n": -1.8,
      "x": 5.7,
      "m": 1.6
    },
    "12.5_kHz": {
      "f": 12500.0,
      "n": 3.1,
      "x": 10.6,
      "m": 6.5
    },
    "16.0_kHz": {
      "f": 16000.0,
      "n": 8.1,
      "x": 15.6,
      "m": 11.5
    },
    "20.0_kHz": {
      "f": 20000.0,
      "n": 13.3,
      "x": 20.8,
      "m": 16.7
    }
  }
}
```

**Field Reference:**

- `ts`: ISO8601 timestamp
- `node`: Name of this BirdNET-Go instance
- `src`: Audio source identifier
- `nm`: Human-readable name of the source
- `dur`: Measurement duration in seconds
- `b`: Octave bands object containing measurements for each frequency band
  - Band key format: `<frequency>_<unit>` (e.g., "1.0_kHz", "250.0_Hz")
  - `f`: Center frequency in Hz
  - `n`: Minimum dB level (1 decimal place)
  - `x`: Maximum dB level (1 decimal place)
  - `m`: Mean/average dB level (1 decimal place)

Example Home Assistant configuration (single source). This reads the shared `birdnet/soundlevel` topic without a source filter, so on a multi-source install it mixes every source's readings into one sensor. Modern Home Assistant configures MQTT sensors under the `mqtt:` key; the older `sensor:` block with `platform: mqtt` was removed in Home Assistant 2022.9:

```yaml
mqtt:
  sensor:
    - name: "Bird Station Sound Level 1kHz"
      state_topic: "birdnet/soundlevel"
      value_template: "{{ value_json.b['1.0_kHz'].m }}"
      unit_of_measurement: "dB"
      device_class: "sound_pressure"
      state_class: "measurement"
```

For multiple sources, prefer Home Assistant discovery: when it is enabled, BirdNET-Go creates a per-source Sound Level sensor automatically, and each one reads its own topic (`<base_topic>/sources/<source_id>/soundlevel`), so no manual YAML is needed. For manual YAML without discovery, filter by source with a trigger-based template sensor that matches the payload's `src` field. Replace `rtsp_65c31a0b` with your source ID (as listed by `/api/v2/system/audio/sources`):

```yaml
template:
  - trigger:
      - platform: mqtt
        topic: "birdnet/soundlevel"
    condition:
      - condition: template
        value_template: "{{ trigger.payload_json.src == 'rtsp_65c31a0b' }}"
    sensor:
      - name: "Backyard Sound Level 1kHz"
        state: "{{ trigger.payload_json.b['1.0_kHz'].m }}"
        unit_of_measurement: "dB"
        device_class: sound_pressure
        state_class: measurement
```

##### SSE Streaming

Access real-time sound level data via the SSE endpoint:

```
GET /api/v2/soundlevels/stream
```

##### Prometheus Metrics

Sound level data is exposed as Prometheus metrics:

- `myaudio_octave_band_level_db`, `myaudio_octave_band_min_db`, `myaudio_octave_band_max_db`, `myaudio_octave_band_mean_db`: Level of each 1/3rd octave band, labelled by `source`, `name` and `frequency_band`
- `myaudio_sound_level_db`: Overall sound level of a source (`measurement_type="overall"`), the mean of the band powers
- `myaudio_sound_level_processing_duration_seconds`: Processing time histogram
- `myaudio_sound_level_publishing_total`: Publishing success/error counters

Every sound level series carries the source ID in both the `source` and the `name` label. The display name is not used, because the metrics listener has no authentication. A dashboard that wants the display name can map it from the source ID with relabeling.

#### Performance Considerations

- **CPU Usage**: About 7 ms of CPU per second of 48 kHz audio on a Raspberry Pi 5 (0.7% of one core) and 37 ms per second at 256 kHz
- **Memory**: Under 100 KB per source
- **Network**: Each 10-second measurement produces ~2KB of JSON data per source

#### Use Cases

1. **Environmental Monitoring**: Track noise pollution levels, identify quiet periods for optimal bird detection
2. **Smart Home Integration**: Trigger actions based on ambient noise levels
3. **Research Applications**: Collect standardized acoustic measurements alongside bird detection data
4. **System Diagnostics**: Monitor microphone performance and environmental conditions

#### Technical Details for Advanced Users

##### Digital Signal Processing

Band levels are measured with the go-audio-dsp `octave` package:

1. **1/3rd Octave Band Filtering**:
   - 30 frequency bands according to the ISO 266 preferred series
   - Centre frequencies: 25 Hz to 20 kHz in 1/3rd octave steps; the filters are tuned to the exact base-10 centres `1000 * 10^(n/10)` Hz and the bands are labelled with the nominal frequency
   - One 2nd order IIR band-pass filter per band (RBJ design with bandwidth prewarping), with a width of log2(10^0.1) octaves
   - Non-finite input samples count as 0, so they cannot disturb the filter state

2. **Level Calculation**:
   - Mean square of each band's output over 1-second periods
   - dB conversion: `10 * log10(mean square)` relative to a digital full scale amplitude of 1.0 (a full scale sine reads -3.01 dB)
   - Range: -200 dB to +20 dB

3. **Data Aggregation**:
   - Two-stage aggregation: 1-second levels, then interval statistics
   - Min, max and arithmetic mean of the 1-second dB values for each frequency band

4. **Accuracy**:
   - A steady tone at a band's centre frequency reads its true level
   - White noise reads 1 to 2 dB above an ideal rectangular band, because the noise bandwidth of a second-order band-pass is pi/2 times its 3 dB bandwidth
   - Near the Nyquist frequency the 20 kHz band at 48 kHz is about 3 dB off at its upper edge
   - The first second after a start or a settings change includes the filter start-up transient
   - This is not an IEC 61260-1 class compliant meter

##### Implementation Architecture

- **Modular Design**: Separate processor instances per audio source
- **Non-blocking Architecture**: Audio processing never blocks capture
- **Channel-based Communication**: 100-element buffered channels
- **Concurrent Publishing**: MQTT, SSE, and metrics updated independently
- **Comprehensive Error Handling**: Graceful degradation on errors

##### Current Limitations

> **Important**: The sound level monitoring system has several limitations that users should be aware of:

1. **No Absolute Calibration**:
   - Measurements are **relative only** (not calibrated to dB SPL)
   - Cannot provide absolute sound pressure levels
   - Useful for relative comparisons and trend analysis, not absolute measurements

2. **No Frequency Weighting**:
   - Provides unweighted (linear) frequency response
   - No A-weighting or C-weighting curves implemented
   - May not correlate directly with perceived loudness

3. **Aggregation Interval**:
   - The `interval` setting sets the number of seconds per published measurement (minimum 5, default 10)
   - The underlying levels are always measured over 1-second periods

4. **Limited Statistical Analysis**:
   - Only provides min/max/mean values
   - No percentiles (L10, L50, L90) commonly used in environmental noise assessment
   - No peak detection or peak hold functionality

5. **Hardware Dependencies**:
   - Assumes 16-bit audio at system sample rate (typically 48 kHz)
   - Bands whose upper edge reaches 0.95 of the Nyquist frequency (sample_rate/2) are automatically excluded
   - No compensation for microphone frequency response
   - Not an IEC 61260-1 class meter

##### Debug Options

For troubleshooting or detailed analysis:

```yaml
realtime:
  audio:
    soundlevel:
      debug: true # Enable debug logging
      debug_realtime_logging: true # Enable per-band logging for every interval (verbose!)
```

Debug logs are written by the `analysis.soundlevel` logger module, and its `analysis.soundlevel.metrics` child for the per-band metric updates. No dedicated log file is configured for it by default, so they go to the application log unless you add a file for that module under `logging.modules`. Use `debug_realtime_logging` sparingly as it logs every band of every interval.

##### Extending the System

Advanced users interested in extending the sound level monitoring capabilities should note:

1. **Adding Frequency Weighting**: Could be implemented as post-RMS filter curves
2. **Calibration Support**: Would require known reference signals and microphone sensitivity data
3. **Additional Statistics**: Percentile tracking could be added to the aggregation system
4. **Peak Detection**: True peak tracking would require additional buffer management

The implementation provides a solid foundation for environmental sound monitoring with robust signal processing and comprehensive error handling. While it cannot provide absolute SPL measurements, it excels at relative sound level monitoring and frequency analysis for research and environmental assessment purposes.

##### Changes in this release

Sound level monitoring now uses the go-audio-dsp octave band meter. The previous filters were too narrow near the Nyquist frequency, so the high bands read too low on broadband sound. The high bands now read higher: at 48 kHz by about +6.4 dB in the 20 kHz band, +3.3 dB at 16 kHz, +1.9 dB at 12.5 kHz, +1.2 dB at 10 kHz and +0.7 dB at 8 kHz, with smaller changes down to 2.5 kHz. Bands up to 2 kHz, including the 1 kHz band that the Home Assistant Sound Level sensor shows, change by 0.06 dB or less. At 96 kHz the top band moves by about +1.2 dB and at 256 kHz by +0.1 dB. A steady tone at a band's centre reads the same as before. This affects the MQTT sound level topics, the SSE stream and the Prometheus band gauges. The Prometheus overall sound level, which averages the band powers, rises with broadband high-frequency sound: about +1.8 dB for white noise, +0.3 dB for pink noise and close to 0 dB for typical outdoor sound dominated by low frequencies. Dashboards or automations with thresholds on high bands or on the overall level may need adjusting. Band names and the message format are unchanged. Each source now uses under 100 KB of memory instead of about 11 MB at 48 kHz, and half the CPU on a Raspberry Pi 5.

The `nm` field of the MQTT messages and the `name` field of the SSE stream for signed-in users now show the source name instead of the source ID. The SSE stream sends the source ID as `name` to clients that are not signed in. The `source` field, the per-source MQTT topic and the Home Assistant sensor still use the source ID. The Prometheus sound level series are labelled with the source ID, as before, in both the `source` and the `name` label.

MQTT, SSE and Prometheus each receive every measurement now. Before, with all three enabled, each one received only about a third of them.

### Push Notifications

BirdNET-Go includes a comprehensive push notification system that can send real-time alerts about bird detections, system errors, and important events to your preferred notification services. This feature enables you to stay informed about what's happening at your monitoring station even when you're away from the web interface.

#### Overview

The push notification system supports multiple delivery methods (providers) and can be configured to send different types of notifications to different services based on priority, type, or custom filters. Each provider operates independently with built-in resilience features like automatic retries, circuit breakers, and rate limiting.

#### Configuring Notification URLs

Push notifications for new bird detections include clickable links to view the detection details in the web interface. To ensure these URLs work correctly when accessing BirdNET-Go through a reverse proxy or from remote locations, you need to configure the hostname:

**Configuration Methods (in priority order):**

1. **Config file** - Set `security.host` in your `config.yaml`:

   ```yaml
   security:
     host: "birdnet.home.arpa" # Your public hostname
   ```

2. **Environment variable** - Set `BIRDNET_HOST` (useful for Docker):

   ```bash
   export BIRDNET_HOST=birdnet.home.arpa
   # or with Docker:
   docker run -e BIRDNET_HOST=birdnet.home.arpa tphakala/birdnet-go
   ```

3. **Localhost fallback** - If neither is set, URLs will use `localhost` (works only for direct local access)

**Docker Compose Example:**

```yaml
services:
  birdnet-go:
    image: tphakala/birdnet-go:nightly
    environment:
      - BIRDNET_HOST=birdnet.home.arpa # Set your hostname here
      - TZ=US/Eastern
    # ... rest of configuration
```

**Why This Matters:**

Without proper hostname configuration, notification URLs will show as `http://localhost:8080/ui/detections/12345`, which won't work when clicked from a phone or remote device. With the hostname configured, URLs will correctly show as `http://birdnet.home.arpa/ui/detections/12345`.

> **Note**: A warning will be logged if BirdNET-Go falls back to using localhost for notification URLs. Configure the hostname using either method above to resolve this warning.

#### Supported Providers

BirdNET-Go supports three types of push notification providers:

##### 1. Shoutrrr (Multi-Service)

The [Shoutrrr](https://shoutrrr.nickfedor.com/latest/) provider supports 20+ notification services through a unified URL format, including:

- **Messaging Apps**: Telegram, Discord, Slack, Matrix, Mattermost, Zulip
- **Push Services**: Pushover, Pushbullet, Ntfy
- **Email**: SMTP, SendGrid, Mailgun
- **Smart Home**: Home Assistant, Gotify
- **Incident Management**: Opsgenie, PagerDuty
- **Voice**: Bark (iOS)

**Configuration Example:**

```yaml
notification:
  push:
    enabled: true
    default_timeout: 30s
    max_retries: 3
    retry_delay: 5s

    providers:
      - type: shoutrrr
        enabled: true
        name: "telegram-alerts"
        urls:
          - "telegram://<YOUR_BOT_TOKEN>@telegram?chats=<YOUR_CHAT_ID>"
        timeout: 10s
        filter:
          types: ["error", "detection"]
          priorities: ["critical", "high"]
```

**Shoutrrr URL Format:**

Each service has its own URL format. Common examples:

- **Telegram**: `telegram://<bot_token>@telegram?chats=<chat_id>`
- **Discord**: `discord://<webhook_token>@<webhook_id>` (add `?splitLines=No` if using a custom multi-line message template to prevent each line from becoming a separate embed)
- **Slack**: `slack://token-a/token-b/token-c`
- **Email**: `smtp://username:password@host:port/?from=sender@example.com&to=recipient@example.com`
- **Pushover**: `pushover://shoutrrr:<api_token>@<user_key>`

For complete URL format documentation, see the [Shoutrrr documentation](https://shoutrrr.nickfedor.com/latest/services/overview/).

###### Discord Setup Guide

Discord is one of the most popular notification targets. Here's how to set it up:

**Step 1: Create a Discord Webhook**

1. Open your Discord server
2. Go to **Server Settings** → **Integrations** → **Webhooks**
3. Click **New Webhook**
4. Choose the channel where you want notifications to appear
5. Copy the webhook URL. It looks like: `https://discord.com/api/webhooks/1234567890/abcDEFghiJKLmnoPQRstu`

**Step 2: Convert to Shoutrrr URL Format**

The Discord webhook URL needs to be converted to Shoutrrr's format:

```
Discord webhook:  https://discord.com/api/webhooks/{webhook_id}/{webhook_token}
Shoutrrr format:  discord://{webhook_token}@{webhook_id}
```

For example:

```
https://discord.com/api/webhooks/1234567890/abcDEFghiJKLmnoPQRstu
→ discord://abcDEFghiJKLmnoPQRstu@1234567890
```

**Step 3: Configure in BirdNET-Go**

Via the web UI:

1. Go to **Settings** → **Notifications** → **Channels**
2. Click **Add Provider**
3. Set type to **Shoutrrr**, enter the `discord://...` URL
4. Make sure filter types include **detection** and **warning**
5. Click **Save**

Or via `config.yaml`:

```yaml
notification:
  push:
    enabled: true
    providers:
      - type: shoutrrr
        enabled: true
        name: "discord"
        urls:
          - "discord://<webhook_token>@<webhook_id>"
        timeout: 10s
        filter:
          types: ["detection", "warning"]
```

**Discord Rich Embeds with Thumbnails**

For rich notifications with bird images, species fields, and color-coded embeds, use the **webhook provider** instead of Shoutrrr. This sends Discord's native embed format directly:

```yaml
notification:
  push:
    enabled: true
    providers:
      - type: webhook
        enabled: true
        name: "discord-rich"
        endpoints:
          - url: "https://discord.com/api/webhooks/<id>/<token>"
            method: POST
            headers:
              Content-Type: "application/json"
            timeout: 10s
        filter:
          types: ["detection"]
        template: >-
          {"embeds":[{"title":"{{.Title}}",
          "description":"{{.Message}}",
          "color":3066993,
          "thumbnail":{"url":"{{index .Metadata `bg_image_url`}}"},
          "fields":[
          {"name":"Species","value":"{{index .Metadata `species`}}","inline":true},
          {"name":"Confidence","value":"{{index .Metadata `bg_confidence_percent`}}%","inline":true},
          {"name":"Location","value":"{{index .Metadata `bg_location`}}","inline":true}],
          "footer":{"text":"BirdNET-Go"}}]}
```

This produces Discord messages with:

- Bird species thumbnail image
- Green color bar (color code `3066993` = green; use `15158332` for red, `3447003` for blue)
- Species name, confidence, and location as inline fields

> **Note**: The `bg_*` metadata fields (bird image URL, confidence, location, etc.) are populated for detection notifications. See the detection metadata fields in the [Webhook section](#2-webhook-custom-http) below for the full list.

**Troubleshooting Discord**

- **Notifications not arriving?** Make sure push notifications are enabled and the filter types include `detection`. New species detections use notification type `detection`.
- **"Test Provider" works but real detections don't?** Check that the daylight filter isn't blocking detections for nocturnal species during daytime (Settings → Detection Filters).
- **Settings lost after restart?** Ensure the config file is writable and the settings were saved (check for a success toast in the web UI).
- **Empty thumbnail in rich embeds?** The `bg_image_url` field requires the image provider cache to have fetched the species image. The first detection of a species may not have an image immediately.

##### 2. Webhook (Custom HTTP)

The webhook provider sends notifications as HTTP requests to custom endpoints, ideal for integrating with your own services, APIs, or automation platforms.

**Features:**

- Supports POST, PUT, and PATCH methods
- Multiple authentication types (Bearer, Basic, Custom headers)
- Custom JSON templates
- Multiple endpoints with failover
- Secure secret management (environment variables and files)

**Configuration Example:**

```yaml
notification:
  push:
    providers:
      - type: webhook
        enabled: true
        name: "api-service"
        endpoints:
          - url: "https://api.example.com/webhooks/birdnet"
            method: POST
            timeout: 10s
            headers:
              Content-Type: "application/json"
            auth:
              type: bearer
              token: "${API_TOKEN}" # Reads from environment variable
        filter:
          types: ["detection"]
          metadata_filters:
            confidence: ">0.8"
```

**Authentication Types:**

1. **Bearer Token** (recommended for most APIs):

```yaml
auth:
  type: bearer
  token: "${API_TOKEN}" # From environment variable
  # OR
  token_file: "/run/secrets/api_token" # From file (Kubernetes/Docker Swarm)
```

2. **Basic Authentication**:

```yaml
auth:
  type: basic
  user: "${API_USER}"
  pass: "${API_PASSWORD}"
```

3. **Custom Header**:

```yaml
auth:
  type: custom
  header: "X-API-Key"
  value: "${API_KEY}"
```

**Custom JSON Template:**

You can customize the JSON payload sent to your webhook:

```yaml
template: |
  {
    "event": "{{.Type}}",
    "severity": "{{.Priority}}",
    "bird": "{{.Title}}",
    "details": "{{.Message}}",
    "time": "{{.Timestamp}}",
    "confidence": {{.Metadata.confidence}}
  }
```

Available template fields:

- `{{.ID}}` - Notification unique ID
- `{{.Type}}` - Notification type (error, warning, info, detection, system)
- `{{.Priority}}` - Priority level (critical, high, medium, low)
- `{{.Title}}` - Notification title
- `{{.Message}}` - Notification message
- `{{.Component}}` - Component that generated the notification
- `{{.Timestamp}}` - ISO 8601 timestamp
- `{{index .Metadata "key"}}` - Any metadata field (use backticks inside YAML: `` `key` ``)

**Detection metadata fields** (available for bird detection notifications):

| Template Syntax                               | Description                           |
| --------------------------------------------- | ------------------------------------- |
| `{{index .Metadata "species"}}`               | Bird common name                      |
| `{{index .Metadata "scientific_name"}}`       | Scientific name                       |
| `{{index .Metadata "confidence"}}`            | Confidence (0.0-1.0)                  |
| `{{index .Metadata "bg_image_url"}}`          | Bird species thumbnail URL            |
| `{{index .Metadata "bg_confidence_percent"}}` | Confidence as percentage (e.g., "99") |
| `{{index .Metadata "bg_detection_time"}}`     | Detection time (e.g., "14:30:45")     |
| `{{index .Metadata "bg_detection_date"}}`     | Detection date (e.g., "2026-03-21")   |
| `{{index .Metadata "bg_detection_id"}}`       | Database detection ID                 |
| `{{index .Metadata "bg_detection_url"}}`      | Full URL to detection in web UI       |
| `{{index .Metadata "bg_location"}}`           | Formatted coordinates                 |
| `{{index .Metadata "bg_latitude"}}`           | GPS latitude                          |
| `{{index .Metadata "bg_longitude"}}`          | GPS longitude                         |

##### 3. Script (Custom Scripts)

The script provider executes custom shell scripts or programs, allowing complete control over notification handling. Perfect for custom integrations, logging, or triggering actions based on detections.

**Configuration Example:**

```yaml
notification:
  push:
    providers:
      - type: script
        enabled: true
        name: "custom-handler"
        command: "/usr/local/bin/notify.sh"
        args: ["--mode", "production"]
        environment:
          SLACK_WEBHOOK: "${SLACK_WEBHOOK_URL}"
          LOG_PATH: "/var/log/birdnet"
        input_format: both # "json", "env", or "both"
        filter:
          types: ["detection"]
          priorities: ["high", "critical"]
```

**Input Formats:**

- **`env`**: Data passed only through environment variables
- **`json`**: Data passed as JSON on stdin
- **`both`**: Data passed via both environment variables and JSON stdin

**Environment Variables Provided:**

When your script runs, these variables are automatically set:

- `NOTIFICATION_ID` - Unique identifier
- `NOTIFICATION_TYPE` - error, warning, info, detection, or system
- `NOTIFICATION_PRIORITY` - critical, high, medium, or low
- `NOTIFICATION_TITLE` - Notification title
- `NOTIFICATION_MESSAGE` - Notification message
- `NOTIFICATION_COMPONENT` - Source component
- `NOTIFICATION_TIMESTAMP` - ISO 8601 timestamp
- `NOTIFICATION_METADATA_JSON` - JSON string of metadata

**Example Script:**

```bash
#!/bin/bash
# notify.sh - Example notification handler

# Read environment variables
TYPE="$NOTIFICATION_TYPE"
TITLE="$NOTIFICATION_TITLE"
MESSAGE="$NOTIFICATION_MESSAGE"

# Read JSON from stdin if input_format is "json" or "both"
if [ "$INPUT_FORMAT" != "env" ]; then
    JSON=$(cat)
    # Parse JSON with jq if available
    CONFIDENCE=$(echo "$JSON" | jq -r '.metadata.confidence // "N/A"')
fi

# Custom logic based on notification type
case "$TYPE" in
    detection)
        echo "[$(date)] Bird detected: $TITLE (confidence: $CONFIDENCE)" >> /var/log/birds.log
        # Send to custom service
        curl -X POST "$SLACK_WEBHOOK" -d "{\"text\":\"$TITLE detected!\"}"
        ;;
    error)
        echo "[$(date)] ERROR: $MESSAGE" >> /var/log/errors.log
        # Send alert
        ;;
esac

exit 0
```

#### Notification Filters

Filters control which notifications are sent to each provider. You can filter by type, priority, component, or custom metadata fields.

##### Filter by Type

Limit notifications to specific types:

```yaml
filter:
  types: ["error", "detection"] # Only errors and detections
```

Available types:

- `error` - System errors and failures
- `warning` - Warnings and potential issues
- `info` - Informational messages
- `detection` - Bird detection events
- `system` - System status changes

##### Filter by Priority

Limit notifications to specific priority levels:

```yaml
filter:
  priorities: ["critical", "high"] # Only urgent notifications
```

Available priorities:

- `critical` - Immediate action required
- `high` - Important but not urgent
- `medium` - Normal priority
- `low` - Informational only

##### Filter by Component

Limit notifications from specific system components:

```yaml
filter:
  components: ["birdnet", "audio"] # Only BirdNET and audio components
```

##### Filter by Metadata

Filter based on notification metadata, including confidence thresholds for bird detections:

```yaml
filter:
  metadata_filters:
    confidence: ">0.8" # Only high-confidence detections
    species: "Northern Cardinal" # Only specific species
```

**Confidence Operators:**

- `>` - Greater than (e.g., `">0.8"`)
- `>=` - Greater than or equal to (e.g., `">=0.75"`)
- `<` - Less than (e.g., `"<0.5"`)
- `<=` - Less than or equal to (e.g., `"<=0.6"`)
- `=` or `==` - Equal to (e.g., `"=0.9"`)

**Example: High-Confidence Rare Species Alerts:**

```yaml
filter:
  types: ["detection"]
  priorities: ["high", "critical"]
  metadata_filters:
    confidence: ">=0.85" # Only 85%+ confidence
```

#### Advanced Configuration

##### Circuit Breaker

The circuit breaker automatically disables failing providers temporarily to prevent cascading failures:

```yaml
notification:
  push:
    circuit_breaker:
      enabled: true
      max_failures: 5 # Failures before circuit opens
      timeout: 30s # Time before retry attempt
      half_open_max_requests: 1 # Test requests in half-open state
```

**How it works:**

1. **Closed** (normal): All requests pass through
2. **Open** (after max_failures): All requests blocked
3. **Half-Open** (after timeout): Limited test requests allowed
4. **Returns to Closed**: If test requests succeed

##### Health Checks

Periodic health checks verify provider availability:

```yaml
notification:
  push:
    health_check:
      enabled: true
      interval: 60s # Check every minute
      timeout: 10s # Health check timeout
```

##### Rate Limiting

Prevents overwhelming external APIs with too many requests:

```yaml
notification:
  push:
    rate_limiting:
      enabled: true
      requests_per_minute: 60 # Average request rate
      burst_size: 10 # Maximum burst capacity
```

> **Note**: Rate limiting is disabled by default. Circuit breakers usually provide sufficient protection.

#### Complete Configuration Example

Here's a complete example showing multiple providers with different filters:

```yaml
notification:
  push:
    enabled: true
    default_timeout: 30s
    max_retries: 3
    retry_delay: 5s

    # Protection features
    circuit_breaker:
      enabled: true
      max_failures: 5
      timeout: 30s
      half_open_max_requests: 1

    health_check:
      enabled: true
      interval: 60s
      timeout: 10s

    rate_limiting:
      enabled: false # Use circuit breakers instead

    providers:
      # Telegram: Critical errors and high-confidence detections
      - type: shoutrrr
        enabled: true
        name: "telegram-critical"
        urls:
          - "telegram://${TELEGRAM_BOT_TOKEN}@telegram?chats=${TELEGRAM_CHAT_ID}"
        timeout: 10s
        filter:
          types: ["error", "detection"]
          priorities: ["critical", "high"]
          metadata_filters:
            confidence: ">0.9"

      # Webhook: All detections for data analysis
      - type: webhook
        enabled: true
        name: "analysis-api"
        endpoints:
          - url: "https://api.example.com/birds"
            auth:
              type: bearer
              token: "${API_TOKEN}"
        filter:
          types: ["detection"]

      # Script: Rare species alerts with custom handling
      - type: script
        enabled: true
        name: "rare-bird-alert"
        command: "/usr/local/bin/rare_bird_notify.sh"
        input_format: both
        filter:
          types: ["detection"]
          priorities: ["high", "critical"]
          metadata_filters:
            confidence: ">=0.85"

      # Discord: System status updates
      - type: shoutrrr
        enabled: true
        name: "discord-status"
        urls:
          - "discord://${DISCORD_WEBHOOK_TOKEN}@${DISCORD_WEBHOOK_ID}"
        filter:
          types: ["system", "warning"]
```

#### Security Best Practices

**1. Never Commit Secrets**

Always use environment variables or secret files for sensitive data:

```yaml
# ❌ NEVER do this (hardcoded secret)
token: "123456789:ABCdefGHIjklMNOpqrsTUVwxyz"

# ✅ DO this (environment variable)
token: "${TELEGRAM_BOT_TOKEN}"

# ✅ OR this (secret file)
token_file: "/run/secrets/telegram_token"
```

**2. Environment Variables**

Set environment variables when running BirdNET-Go:

```bash
# Docker
docker run -e TELEGRAM_BOT_TOKEN="your-token" birdnet-go

# Docker Compose
echo "TELEGRAM_BOT_TOKEN=your-token" > .env

# Binary
export TELEGRAM_BOT_TOKEN="your-token"
./birdnet-go realtime
```

**3. Secret Files (Kubernetes/Docker Swarm)**

For orchestrated deployments, mount secrets as files:

```yaml
# Kubernetes
apiVersion: v1
kind: Secret
metadata:
  name: birdnet-secrets
stringData:
  telegram-token: "your-token"

# Then reference in config
token_file: "/run/secrets/telegram-token"
```

**4. File Permissions**

Ensure secret files have restrictive permissions:

```bash
chmod 0400 /path/to/secret  # Read-only for owner
```

#### Troubleshooting

##### Common Issues

**Notifications Not Sending:**

1. Check provider is enabled: `enabled: true`
2. Verify filter settings aren't too restrictive
3. Check logs for error messages
4. Test authentication credentials
5. Verify network connectivity

**Circuit Breaker Blocking Requests:**

- Circuit breaker opens after repeated failures
- Wait for timeout period (default 30s)
- Check provider configuration and credentials
- Review logs for underlying errors

**Shoutrrr URL Errors:**

- Verify URL format matches service documentation
- Test URL with `shoutrrr send` CLI tool
- Check special characters are properly encoded
- Ensure bot tokens and IDs are correct
- A provider whose URL is rejected is not started. The notification bell names the provider and the reason; other providers keep working.
- Enter the final address of your server. A redirect to another host, from HTTPS to HTTP, or one that turns the POST into a GET (301 and 302) is not followed. The message is sent once and logged as failed, and the notification bell reports the first one for each provider. A webhook that acts on the message and then redirects, such as a Google Apps Script web app, still receives it; you can then delete the notice.
- Email senders and recipients need a full address: `root@localhost`, not `root`.

**Script Provider Not Working:**

1. Verify script has execute permissions: `chmod +x script.sh`
2. Check script path is absolute
3. Test script manually with environment variables
4. Review script exit codes (0 = success)
5. Check script logs/output

**Webhook Authentication Failing:**

- Verify environment variables are set correctly
- Check secret file paths and permissions
- Test webhook endpoint with curl:
  ```bash
  curl -H "Authorization: Bearer YOUR_TOKEN" \
       -X POST https://api.example.com/webhook \
       -d '{"test": true}'
  ```
- Review API provider documentation

##### Debug Logging

Enable debug logging to troubleshoot issues:

```yaml
debug: true # Enable global debug logging

notification:
  push:
    enabled: true
    # ... rest of config
```

Debug logs will show:

- Provider initialization
- Filter evaluation decisions
- Circuit breaker state changes
- Retry attempts
- Detailed error messages

#### Use Case Examples

##### 1. Rare Species Alerts to Phone

Send immediate alerts for rare species with high confidence:

```yaml
- type: shoutrrr
  enabled: true
  name: "rare-bird-phone"
  urls:
    - "pushover://shoutrrr:${PUSHOVER_TOKEN}@${PUSHOVER_USER}"
  filter:
    types: ["detection"]
    priorities: ["high", "critical"]
    metadata_filters:
      confidence: ">0.85"
```

##### 2. Error Monitoring to Team Chat

Send system errors to team Slack channel:

```yaml
- type: shoutrrr
  enabled: true
  name: "team-slack"
  urls:
    - "slack://${SLACK_TOKEN_A}/${SLACK_TOKEN_B}/${SLACK_TOKEN_C}"
  filter:
    types: ["error", "warning"]
    priorities: ["critical", "high"]
```

##### 3. Data Pipeline Integration

Send all detections to data analysis API:

```yaml
- type: webhook
  enabled: true
  name: "data-pipeline"
  endpoints:
    - url: "https://data.example.com/ingest"
      auth:
        type: bearer
        token: "${DATA_API_TOKEN}"
  filter:
    types: ["detection"]
```

##### 4. Custom Home Automation

Trigger custom actions via script (turn on lights, play sounds, etc.):

```yaml
- type: script
  enabled: true
  name: "home-automation"
  command: "/home/automation/bird_detected.sh"
  input_format: env
  filter:
    types: ["detection"]
    metadata_filters:
      confidence: ">0.75"
```

### Species Tracking System

BirdNET-Go includes an intelligent species tracking system that helps you discover and monitor bird activity patterns at your location. This feature automatically tracks when new bird species appear and highlights them with special badges to make discoveries easy to spot.

#### How Species Tracking Works

The species tracking system runs automatically in the background, analyzing each bird detection and comparing it against your historical data. When BirdNET-Go detects a bird species that hasn't been seen recently (or ever), it adds special badges to help you notice these exciting discoveries.

#### Types of Species Tracking

The system tracks three different types of "new" species appearances:

##### 🌟 **New Species** (Lifetime First)

- **What it means**: A bird species detected for the very first time at your location
- **Visual indicator**: Animated golden star that gently wiggles to catch your attention
- **When shown**: For 7 days after the first detection (configurable via `newSpeciesWindowDays`)
- **Perfect for**: Discovering birds that have never visited your area before, tracking range expansions, or celebrating truly rare visitors

##### 📅 **New This Year** (Annual First)

- **What it means**: A bird species detected for the first time since the yearly reset date (January 1 by default)
- **Visual indicator**: Blue calendar icon
- **When shown**: For 7 days after the first detection of the year (configurable via `yearlyTracking.windowDays`)
- **Resets**: January 1st each year (configurable via `yearlyTracking.resetMonth` and `resetDay`)
- **Perfect for**: Tracking yearly visitors, seasonal patterns, and migration timing

##### 🌿 **New This Season** (Seasonal First)

- **What it means**: A bird species detected for the first time this season
- **Visual indicator**: Green leaf icon
- **When shown**: For 7 days after the first seasonal detection (configurable via `seasonalTracking.windowDays`)
- **Seasons**: Spring (March 20), Summer (June 21), Fall (September 22), Winter (December 21) - automatically adjusted for hemisphere
- **Perfect for**: Monitoring seasonal migrations, breeding arrivals, and wintering species

> **Smart Hemisphere Detection**: The system automatically adjusts seasonal definitions based on your latitude - if you're in the Southern Hemisphere, the seasons are flipped appropriately.

#### Where You'll See the Badges

**Dashboard Summary**: The badges appear next to species names in your daily detection summary on the main dashboard. Simply look for the animated star, calendar, or leaf icons.

**Real-time Updates**: New badges appear immediately when species are detected - no need to refresh the page.

**Tooltips**: Hover over any badge to see detailed information like "New species (first seen 2 days ago)" or "First time this spring (3 days ago)".

#### Badge Priority System

When a species qualifies for multiple badges (for example, a bird that's both new this year AND new this season), the system shows only the most significant badge:

1. **🌟 New Species** (highest priority - truly first-time visitors)
2. **📅 New This Year** (medium priority - annual firsts)
3. **🌿 New This Season** (lowest priority - seasonal appearances)

#### Configuration Options

The species tracking system is enabled by default with sensible settings. You can customize it through the web interface settings or directly in your `config.yaml` file under `realtime.speciesTracking`:

##### Main Tracking Settings

- **Enable/Disable** (`enabled`): Turn the entire tracking system on or off (default: `true`)
- **New Species Window** (`newSpeciesWindowDays`): How many days to display the 🌟 "New Species" badge after a bird is detected for the first time ever at your location (default: `7` days)
- **Database Sync Interval** (`syncIntervalMinutes`): How often the system checks the database for historical data and updates tracking information (default: `60` minutes)

##### Yearly Tracking Settings

Configure how the system tracks first arrivals each year, counted from the reset date:

- **Enable Yearly Tracking** (`yearlyTracking.enabled`): Turn yearly tracking on/off (default: `true`)
- **Reset Date** (`yearlyTracking.resetMonth` and `resetDay`): When to reset the yearly list
  - Default: January 1st (`resetMonth: 1`, `resetDay: 1`)
  - Example: For a June-to-May year, set `resetMonth: 6`, `resetDay: 1`
- **Badge Display Window** (`yearlyTracking.windowDays`): How many days to show the 📅 "New This Year" badge (default: `7` days)

##### Seasonal Tracking Settings

Configure how the system tracks first arrivals each season:

- **Enable Seasonal Tracking** (`seasonalTracking.enabled`): Turn seasonal tracking on/off (default: `true`)
- **Badge Display Window** (`seasonalTracking.windowDays`): How many days to show the 🌿 "New This Season" badge (default: `7` days)
- **Season Definitions** (`seasonalTracking.seasons`): Customize when each season begins
  - **Automatic Hemisphere Detection**: If you don't specify custom seasons, the system automatically adjusts based on your latitude:
    - Northern Hemisphere (latitude > 10°): Spring starts March 20, Summer June 21, etc.
    - Southern Hemisphere (latitude < -10°): Seasons are shifted by 6 months
    - Equatorial regions (latitude -10° to 10°): Uses wet/dry season patterns
  - **Custom Seasons**: You can define your own seasonal boundaries to match local conditions:
    ```yaml
    seasons:
      spring:
        startMonth: 3 # March
        startDay: 20 # Day 20
      # Add more seasons as needed
    ```

##### Time Period Examples

Here are some common configuration scenarios:

**Default settings** (balanced for most users):

```yaml
speciesTracking:
  newSpeciesWindowDays: 7 # Show new species badges for a week
  yearlyTracking:
    windowDays: 7 # Show yearly badges for a week
  seasonalTracking:
    windowDays: 7 # Show seasonal badges for a week
```

**Extended visibility** (for users who check less frequently):

```yaml
speciesTracking:
  newSpeciesWindowDays: 14 # Show new species badges for 2 weeks
  yearlyTracking:
    windowDays: 14 # Show yearly badges for 2 weeks
  seasonalTracking:
    windowDays: 14 # Show seasonal badges for 2 weeks
  syncIntervalMinutes: 30 # Check database more frequently
```

**Research/documentation focus** (longer retention for rare events):

```yaml
speciesTracking:
  newSpeciesWindowDays: 30 # Show lifetime firsts for a month
  yearlyTracking:
    windowDays: 21 # Show yearly firsts for 3 weeks
  seasonalTracking:
    windowDays: 14 # Show seasonal firsts for 2 weeks
```

**Custom birding year** (October to September for fall migration focus):

```yaml
speciesTracking:
  yearlyTracking:
    resetMonth: 10 # Reset on October 1st
    resetDay: 1
    windowDays: 14 # Extended visibility during migration
```

**Tropical/equatorial regions** (custom wet/dry seasons):

```yaml
speciesTracking:
  seasonalTracking:
    seasons:
      wet:
        startMonth: 4 # April - start of wet season
        startDay: 1
      dry:
        startMonth: 10 # October - start of dry season
        startDay: 1
```

#### Practical Benefits

**For Casual Birdwatchers**:

- Never miss when a new species visits your yard
- Easily spot seasonal patterns in bird activity
- Get excited about first-of-the-year sightings

**For Serious Birders**:

- Track migration timing and patterns
- Monitor range expansions and climate-related shifts
- Document seasonal abundance changes
- Build comprehensive species lists for your location

**For Researchers**:

- Collect systematic data on species occurrence patterns
- Monitor long-term changes in bird communities
- Track phenological shifts in migration and breeding timing

#### Tips for Best Results

1. **Give it Time**: The system becomes more useful after running for several weeks or months to build up historical data
2. **Stable Location**: Best results come from monitoring a consistent location over time
3. **Check Regularly**: Visit your dashboard daily during migration seasons to catch the most exciting discoveries
4. **Seasonal Awareness**: Pay extra attention during spring and fall migrations when new species are most likely to appear

The species tracking system transforms your BirdNET-Go installation from a simple detector into an intelligent monitoring system that helps you understand the changing patterns of bird life at your location throughout the year.

### Integration Options

The application offers several integration points:

- **Server-Sent Events (SSE) API** for real-time detection streaming.
  - Provides live bird detection data as it happens
  - Compatible with any programming language or platform that supports SSE
  - Includes species metadata, confidence scores, and thumbnail images
  - No authentication required for read-only access
  - Perfect for building custom dashboards, mobile apps, or integration with other systems

* MQTT support for IoT ecosystems.
  - The `retain` flag in MQTT settings is recommended for Home Assistant integration to ensure sensor states are preserved across restarts.
  - With Home Assistant discovery enabled, each detection with a source ID is also published to a per-source topic, `<base_topic>/sources/<source_id>`, and each source's discovered sensors read their own topic. Here `<source_id>` is the source's internal ID (for example `rtsp_65c31a0b`, as listed by `/api/v2/system/audio/sources`), not its display name, with any character other than letters, digits, `_` and `-` replaced by `_`. A detection from one source therefore does not change another source's sensors. The shared `<base_topic>` still carries every detection, so a subscriber to `<base_topic>/#` receives each message twice (once on the shared topic and once on the per-source topic) while discovery is enabled; subscribe to `<base_topic>` or `<base_topic>/+` to avoid the duplicate. Brokers with topic ACLs must allow publishing to `<base_topic>/sources/#` (and allow Home Assistant to read it), otherwise the discovered sensors stay unknown.
  - After upgrading, each source's discovered sensors read as unknown until that source's next detection (or next sound level reading, if sound level monitoring is on), because the new per-source topics have no retained message yet. They populate as soon as new data arrives.
  - The MQTT delivered-message metrics count both publishes: while discovery is enabled, each detection with a source ID increments the counter twice, once for the shared topic and once for the per-source topic.
  - Turning Home Assistant discovery off removes BirdNET-Go's entities from Home Assistant (if the broker is unreachable at that moment, on the next successful connection). Deleting a stream or audio source in settings removes its entities; disabling a stream keeps them, so they resume when it is enabled again. Renaming a source removes the entities under its old name and publishes them under the new one. A source that merely restarts (watchdog, quiet hours, a brief unplug) keeps its entities and retained state. Turning sound level monitoring off removes the Sound Level sensor.
  - Changing the node name (main name) or the discovery prefix publishes the entities under the new identity but does not remove the old ones; delete the old BirdNET-Go device in Home Assistant.
* Telemetry endpoint compatible with Prometheus.
* BirdWeather API integration for community data sharing.
  - **About BirdWeather:** [BirdWeather.com](https://www.birdweather.com/) is a citizen science platform that collects bird vocalizations from stations around the world. It uses the BirdNET model (developed by Cornell Lab of Ornithology and Chemnitz University of Technology) for identification. Uploading data helps contribute to this global library.
  - **Getting a BirdWeather ID/Token:** To upload data, you need an ID (also referred to as a Token). This process is now automated:
    1. Create an account at [app.birdweather.com/login](https://app.birdweather.com/login).
    2. Go to your account's station page: [app.birdweather.com/account/stations](https://app.birdweather.com/account/stations).
    3. Create a new station, ensuring the Latitude and Longitude match your BirdNET-Go configuration (`birdnet.latitude` and `birdnet.longitude`).
    4. Copy the generated station ID/Token into the `realtime.birdweather.id` field in your BirdNET-Go configuration.
  - **Data Sharing Consent:** By configuring and enabling BirdWeather uploads with your ID/Token, you consent to sharing your soundscape snippets and detection data with BirdWeather.
* Custom actions that can be triggered on species detection.
* Built-in connection testers (via Web UI) for BirdWeather and MQTT to verify configuration.
  - The testers perform multi-stage checks (connectivity, authentication, test uploads/publishes) and provide feedback, including troubleshooting hints and rate limit information (for BirdWeather).

## Real-time Detection API (Server-Sent Events)

BirdNET-Go provides a Server-Sent Events (SSE) API that streams bird detections in real-time as they happen. This allows you to build custom applications, dashboards, or integrations that react immediately to new bird detections.

### Authentication Policy

**The SSE API endpoints are intentionally designed as public APIs with no authentication requirement.** This design choice enables:

- Easy integration with third-party applications and services
- Simple development and testing of custom clients
- Compatibility with embedded systems and IoT devices
- Reduced complexity for read-only access to detection data

The endpoints include built-in rate limiting (10 requests per minute per client; IPv6 clients are counted per /64) to prevent abuse while maintaining open access.

> **🔒 Need Authentication?** If you require password protection for the detection stream API, please file a feature request by creating a GitHub issue at [https://github.com/tphakala/birdnet-go/issues](https://github.com/tphakala/birdnet-go/issues). Include your specific use case and security requirements to help guide the implementation.

### API Endpoints

#### Detection Stream Endpoint

**URL:** `GET /api/v2/detections/stream`  
**Authentication:** None required (public endpoint)  
**Rate Limiting:** 10 connections per minute per client (IPv6 clients are counted per /64)

The SSE stream sends different types of events:

#### 1. Connection Event

Sent immediately when a client connects to confirm the connection is established.

```json
{
  "clientId": "550e8400-e29b-41d4-a716-446655440000",
  "message": "Connected to detection stream"
}
```

#### 2. Detection Event

Sent when a new bird detection occurs and passes all filters.

```json
{
  "id": 12345,
  "date": "2024-01-15",
  "time": "08:30:45",
  "source": "USB Audio Device",
  "beginTime": "2024-01-15T08:30:45Z",
  "endTime": "2024-01-15T08:31:00Z",
  "speciesCode": "EABL1",
  "scientificName": "Turdus merula",
  "commonName": "Eurasian Blackbird",
  "confidence": 0.87,
  "verified": "unverified",
  "locked": false,
  "latitude": 60.1699,
  "longitude": 24.9384,
  "clipName": "eurasian_blackbird_87p_20240115T083045Z.wav",
  "birdImage": {
    "url": "/api/v2/media/image/Turdus%20merula",
    "attribution": "Image by Photographer Name",
    "license": "CC BY-SA 4.0",
    "licenseUrl": "https://creativecommons.org/licenses/by-sa/4.0/"
  },
  "timestamp": "2024-01-15T08:30:45.123Z",
  "eventType": "new_detection"
}
```

`birdImage.url` is a path on this BirdNET-Go instance, not an address on the image
provider. It is always present, so it is not a signal that an image exists: the server
resolves species images in the background, and the endpoint answers `503` while a fetch
is still in flight and `404` for a species that has no image. Resolve it against your
BirdNET-Go base URL and handle both statuses, retrying a `503` after the `Retry-After`
it advertises.

#### 3. Heartbeat Event

Sent every 30 seconds to keep the connection alive and provide connection status.

```json
{
  "timestamp": 1705312245,
  "clients": 3
}
```

#### Connection Status Endpoint

**URL:** `GET /api/v2/sse/status`  
**Authentication:** None required (public endpoint)  
**Rate Limiting:** Standard API rate limits apply

Returns information about the current SSE connection status:

```json
{
  "connected_clients": 3,
  "status": "active"
}
```

### Integration Examples

#### JavaScript/HTML

Perfect for web dashboards or browser-based applications:

```html
<!DOCTYPE html>
<html>
  <head>
    <title>BirdNET-Go Live Detections</title>
  </head>
  <body>
    <div id="detections"></div>

    <script>
      // birdImage.url is a path on the BirdNET-Go instance, so it has to be resolved
      // against the same base URL the stream itself came from.
      const BIRDNET_BASE_URL = "http://localhost:8080";
      const eventSource = new EventSource(
        `${BIRDNET_BASE_URL}/api/v2/detections/stream`,
      );
      const detectionsDiv = document.getElementById("detections");

      eventSource.addEventListener("connected", function (event) {
        const data = JSON.parse(event.data);
        console.log("Connected:", data.message);
      });

      eventSource.addEventListener("detection", function (event) {
        const detection = JSON.parse(event.data);

        // Create detection element
        const detectionElement = document.createElement("div");
        detectionElement.className = "detection";
        detectionElement.innerHTML = `
                 <h3>${detection.commonName}</h3>
                 <p><em>${detection.scientificName}</em></p>
                 <p>Confidence: ${(detection.confidence * 100).toFixed(1)}%</p>
                 <p>Time: ${detection.time}</p>
                 <p>Source: ${detection.source}</p>
                 ${detection.birdImage?.url ? `<img src="${BIRDNET_BASE_URL}${detection.birdImage.url}" alt="${detection.commonName}" style="max-width: 200px;" onerror="this.style.display='none'">` : ""}
             `;

        // Add to top of list
        detectionsDiv.insertBefore(detectionElement, detectionsDiv.firstChild);

        // Keep only last 10 detections
        while (detectionsDiv.children.length > 10) {
          detectionsDiv.removeChild(detectionsDiv.lastChild);
        }
      });

      eventSource.addEventListener("heartbeat", function (event) {
        const data = JSON.parse(event.data);
        console.log(`Heartbeat - ${data.clients} clients connected`);
      });

      eventSource.onerror = function (event) {
        console.error("SSE connection error:", event);
      };
    </script>
  </body>
</html>
```

#### Python

Great for data processing, logging, or integration with other Python applications:

```python
#!/usr/bin/env python3
import sseclient
import json
import requests

def listen_to_detections(base_url="http://localhost:8080"):
    """
    Listen to BirdNET-Go detection stream and process detections.

    Requires: pip install sseclient-py requests
    """
    url = f"{base_url}/api/v2/detections/stream"

    try:
        response = requests.get(url, stream=True, headers={'Accept': 'text/event-stream'})
        client = sseclient.SSEClient(response)

        print("Connected to BirdNET-Go detection stream...")

        for event in client.events():
            if event.event == 'connected':
                data = json.loads(event.data)
                print(f"✅ Connected: {data['message']}")

            elif event.event == 'detection':
                detection = json.loads(event.data)

                # Process the detection
                print(f"🐦 {detection['commonName']} detected!")
                print(f"   Scientific: {detection['scientificName']}")
                print(f"   Confidence: {detection['confidence']:.2f}")
                print(f"   Time: {detection['time']}")
                print(f"   Source: {detection['source']}")

                # Your custom processing here
                process_detection(detection)

            elif event.event == 'heartbeat':
                data = json.loads(event.data)
                print(f"💓 Heartbeat - {data['clients']} clients connected")

    except KeyboardInterrupt:
        print("\n👋 Disconnecting from stream...")
    except Exception as e:
        print(f"❌ Error: {e}")

def process_detection(detection):
    """
    Custom processing function for detections.
    Add your own logic here.
    """
    # Example: Save to file
    with open('detections.log', 'a') as f:
        f.write(f"{detection['time']},{detection['commonName']},{detection['confidence']}\n")

    # Example: Send notification for high confidence detections
    if detection['confidence'] > 0.9:
        send_notification(f"High confidence detection: {detection['commonName']}")

    # Example: Store in database
    # store_in_database(detection)

def send_notification(message):
    """Example notification function"""
    print(f"🔔 Notification: {message}")

if __name__ == "__main__":
    listen_to_detections()
```

#### Node.js

Ideal for server-side applications or building APIs on top of BirdNET-Go:

```javascript
const EventSource = require("eventsource");

class BirdNetGoClient {
  constructor(baseUrl = "http://localhost:8080") {
    this.baseUrl = baseUrl;
    this.eventSource = null;
  }

  connect() {
    const url = `${this.baseUrl}/api/v2/detections/stream`;
    this.eventSource = new EventSource(url);

    this.eventSource.addEventListener("connected", (event) => {
      const data = JSON.parse(event.data);
      console.log("✅ Connected:", data.message);
    });

    this.eventSource.addEventListener("detection", (event) => {
      const detection = JSON.parse(event.data);
      this.onDetection(detection);
    });

    this.eventSource.addEventListener("heartbeat", (event) => {
      const data = JSON.parse(event.data);
      console.log(`💓 Heartbeat - ${data.clients} clients connected`);
    });

    this.eventSource.onerror = (error) => {
      console.error("❌ SSE Error:", error);
    };

    console.log("🔗 Connecting to BirdNET-Go detection stream...");
  }

  onDetection(detection) {
    console.log(`🐦 ${detection.commonName} detected!`);
    console.log(`   Confidence: ${(detection.confidence * 100).toFixed(1)}%`);
    console.log(`   Time: ${detection.time}`);

    // Your custom logic here
    this.processDetection(detection);
  }

  processDetection(detection) {
    // Example: Send to webhook
    // this.sendWebhook(detection);
    // Example: Store in external database
    // this.storeInDatabase(detection);
    // Example: Send push notification
    // this.sendPushNotification(detection);
  }

  disconnect() {
    if (this.eventSource) {
      this.eventSource.close();
      console.log("👋 Disconnected from stream");
    }
  }
}

// Usage
const client = new BirdNetGoClient();
client.connect();

// Graceful shutdown
process.on("SIGINT", () => {
  client.disconnect();
  process.exit(0);
});
```

#### curl (Command Line)

For testing or simple scripting:

```bash
#!/bin/bash

# Simple detection monitor using curl
curl -N -H "Accept: text/event-stream" \
     "http://localhost:8080/api/v2/detections/stream" | \
while IFS= read -r line; do
    if [[ $line == data:* ]]; then
        # Extract JSON data
        json_data="${line#data: }"

        # Parse with jq if available
        if command -v jq &> /dev/null; then
            # Check if it's a detection event
            if echo "$json_data" | jq -e '.commonName' &> /dev/null; then
                species=$(echo "$json_data" | jq -r '.commonName')
                confidence=$(echo "$json_data" | jq -r '.confidence')
                time=$(echo "$json_data" | jq -r '.time')

                echo "🐦 $time: $species (${confidence})"

                # Example: Log to file
                echo "$time,$species,$confidence" >> detections.csv

                # Example: Send desktop notification (Linux)
                # notify-send "Bird Detected" "$species detected with ${confidence} confidence"
            fi
        else
            echo "Raw data: $json_data"
        fi
    fi
done
```

### Connection Management

#### Automatic Reconnection

The SSE connection can be lost due to network issues or server restarts. Most SSE clients automatically handle reconnection, but you can implement custom reconnection logic:

```javascript
function connectWithRetry(baseUrl, maxRetries = 5) {
  let retryCount = 0;

  function connect() {
    const eventSource = new EventSource(`${baseUrl}/api/v2/detections/stream`);

    eventSource.onopen = function () {
      console.log("✅ Connected to detection stream");
      retryCount = 0; // Reset retry count on successful connection
    };

    eventSource.onerror = function (event) {
      if (retryCount < maxRetries) {
        retryCount++;
        const delay = Math.min(1000 * Math.pow(2, retryCount), 30000); // Exponential backoff, max 30s
        console.log(
          `❌ Connection lost. Retrying in ${delay}ms... (attempt ${retryCount}/${maxRetries})`,
        );

        setTimeout(() => {
          eventSource.close();
          connect();
        }, delay);
      } else {
        console.error("❌ Max retries reached. Please check your connection.");
      }
    };

    return eventSource;
  }

  return connect();
}
```

### Performance Considerations

- **Connection Limits**: The server can handle multiple concurrent SSE connections, but each connection consumes server resources
- **Network Bandwidth**: Each connected client receives all detection events, so bandwidth usage scales with the number of clients
- **Client Processing**: Ensure your client application can process events fast enough to avoid missing detections
- **Heartbeat Monitoring**: Use heartbeat events to detect connection issues and implement automatic reconnection

### Use Cases

#### Real-time Dashboards

Create web-based dashboards that display live bird activity, species counts, and detection trends in real-time.

#### Mobile Applications

Build mobile apps that notify users immediately when interesting species are detected in their area.

#### Data Integration

Stream detection data into time-series databases, data lakes, or analytics platforms for advanced analysis.

#### Automation Systems

Trigger actions in home automation systems, cameras, or other IoT devices based on specific bird detections.

#### Research Applications

Collect real-time data for ornithological research, citizen science projects, or ecological monitoring.

#### Alert Systems

Send notifications via email, SMS, push notifications, or other channels when rare or specific species are detected.

## Species-Specific Settings

BirdNET-Go allows for fine-grained control over how individual species are handled through the `realtime.species` configuration section:

- **Include List (`include`):** A list of species names (matching the labels used by your BirdNET model/locale) that should _always_ be processed and trigger actions if their confidence meets the required threshold. These species bypass any location-based range filtering.
- **Exclude List (`exclude`):** A list of species names that should _always_ be ignored, regardless of their detection confidence. This is useful for filtering out consistently problematic species or non-bird sounds that might be misidentified.
- **Custom Configuration (`config`):** This section allows you to define specific settings for individual species:
  - **Custom Threshold:** You can set a unique `threshold` for a species, overriding the global `birdnet.threshold`. This is useful if you want to be more or less strict for specific birds.
  - **Custom Interval:** You can set a species-specific `interval` (in seconds) to control how frequently detections for that particular species are allowed. Useful for limiting overly vocal species without affecting detection rates for other birds. When set to 0 or omitted, the global `realtime.interval` value is used.
  - **Custom Actions (`actions`):** You can define a custom action to be triggered when a specific species is detected above its threshold. Currently, only one action per species is supported.
    - **Type:** The only supported type is `ExecuteCommand`.
    - **Command:** The full path to the script or executable to run.
    - **Parameters:** A list of values to pass as arguments to the command. Available values are:
      - `CommonName`: The common name of the detected species.
      - `ScientificName`: The scientific name of the detected species.
      - `Confidence`: The detection confidence score (0.0 to 1.0). Note: This is passed as a float; multiply by 100 in your script if you need a percentage.
      - `Time`: The time of the detection (format: HH:MM:SS).
      - `Source`: The audio source identifier (e.g., sound card name or RTSP stream URL).
    - **ExecuteDefaults:** A boolean value (`true` or `false`).
      - If `true` (default), BirdNET-Go will execute **both** your custom command **and** all other configured default actions (like saving to the database, uploading to BirdWeather, sending MQTT messages, etc.).
      - If `false`, BirdNET-Go will **only** execute your custom command for this specific species detection and will _skip_ all default actions.

Example `config` entry:

```yaml
realtime:
  interval: 15 # Default interval for most birds (15 seconds)
  species:
    config:
      "Great Tit":
        threshold: 0.65
        interval: 30 # 30 seconds between detections for this species
      "California Towhee":
        interval: 300 # Limit detections to once every 5 minutes
      "Eurasian Magpie":
        threshold: 0.80
        interval: 120 # 2 minutes between detections
        actions:
          - type: ExecuteCommand
            command: "/home/user/scripts/magpie_alert.sh"
            parameters: ["CommonName", "Time"]
            executedefaults: false # Only run the script, don't save to DB etc.
```

## Log Rotation

Rotation is based on file size only. Once the active log file grows past `logging.file_output.max_size` (megabytes), it is rotated out. The `max_age` (days), `max_rotated_files` (count) and `compress` (gzip) options under `logging.file_output` decide how long rotated files are kept and whether they are compressed. The [Configuration Reference](configuration-reference.md) lists every option in the `logging` section.

This helps manage log files for long-running installations.
