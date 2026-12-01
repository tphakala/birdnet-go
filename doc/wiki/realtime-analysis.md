Real-time analysis requires an audio capture device from which audio is ingested for analysis. The input audio format should be 16-bit, 48000 Hz. Stereo input is acceptable, as it is downmixed to one channel within BirdNET-Go. Mismatching capture settings may reduce the accuracy of the analysis.

Real-time analysis is conducted by loading PCM audio into a memory buffer. This buffer is then accessed every 1.5 seconds by a dedicated thread, which continues until there are 3 seconds of unprocessed audio accumulated. These 3-second audio segments are subsequently fed into the BirdNET model for analysis. This process repeats continuously until the application is terminated.

Results of real-time analysis can be saved to a log file and to SQLite or MySQL/MariaDB databases. The log file format is suitable for use as a chat log overlay in [Open Broadcaster Software](https://obsproject.com/fi) for wildlife streams and similar applications. The database format is suitable for a BirdNET-Pi-like interface, allowing for the visualization of bird observations.

## Setting up audio device

BirdNET-Go uses miniaudio library for audio device access, supported audio backends for miniaudio are

### Linux

- ALSA
- Pulse Audio
- JACK

### Windows

- WASAPI
- DirectSound
- WinMM

### macOS

- Core Audio

For Linux users, the PulseAudio backend is recommended. Additionally, Linux distributions that use PipeWire, specifically with the 'Pipewire-pulse' and 'libpulse' components, have also been tested and confirmed to work.

### Configuring Pulse Audio on Linux

Make sure Pulse Audio is installed on your system and set Pulse Audio to output 16bit 48000 hz audio by editing **/etc/pulse/daemon.conf** to contain following

```ini
default-sample-format = s16le
default-sample-rate = 48000
```

### Configuring Recording device properties on Windows

Make sure that recording device is set to 16 bit 48000 Hz mode, 2 channel source is downmixed to 1 channel internally in BirdNET-Go. I also recommend unchecking "Allow applications to take exclusive control of this device" especially if you plan to run OBS on same system.

![windows_recording_properties](https://github.com/tphakala/birdnet-go/assets/7030001/f994f01a-7614-428d-b7e5-eca274261889)

## Main and BirdNET settings

```yaml
main:
  name: BirdNET-Go
  timeas24h: true
```

Value of (**main name**) is saved in database for each detection which allows identifying source node in multi-node setups sharing same database.

Setting (**main timeas24h: true**) ensures that output timestamps are in the 24-hour format. Set it to false to get 12-hour timestamps instead.

```yaml
birdnet:
  sensitivity: 1.0
  threshold: 0.75
  overlap: 0.0
  latitude: 00.000
  longitude: 00.000
  locale: en
  threads: 0
```

Setting (**birdnet locale**) controls which translations are used for common names of birds in output. Valid locales are documented here [Supported Languages](guide.md#supported-languages-for-species-labels)

Setting (**birdnet threads**) sets how many CPU threads the TensorFlow Lite runtime may use. With 0, BirdNET-Go picks the count itself: every available thread on most machines, or just the performance cores on CPUs that mix performance and efficiency cores. Otherwise use a value from 1 up to the number of CPU cores; anything higher is reduced to the core count.

Setting (**birdnet sensitivity**) controls sigmoid sensitivity of prediction in BirdNET model, valid values are from 0.0 to 1.5, higher value makes model more sensitive.

Setting (**birdnet threshold**) controls minimum confidence of prediction result to be recorded for output, valid values are from 0.0 to 1.0. Low value may cause lot of incorrect detections, high value may cause model to miss many detections.

Setting (**birdnet overlap**) controls overlap between consecutive 3-second analysis windows (`0.0` to `2.99` in `config.yaml`; `0.0` to `2.9` via the `BIRDNET_OVERLAP` environment variable, where higher values are rejected). Higher overlap runs inference more frequently and is used by [Deep Detection](guide.md#deep-detection) to reduce false positives.

The (**birdnet latitude**) and (**birdnet longitude**) settings enable location-based species occurrence filtering. This feature helps to exclude non-native species from your region in the results, thereby reducing incorrect detections. Setting these values to 00.000 disables location-based filtering. Valid values for these settings are required if Birdweather uploads are enabled.

## Configuring output

Configuration file has few settings which controls output of real-time detection results

```yaml
realtime:
  interval: 15
  processingtime: false
  audio:
    export:
      enabled: true
      path: clips/
      type: aac
      ultrasonictype: flac
      bitrate: 96k
  log:
    enabled: true
    path: birdnet.txt
```

Interval setting reduces log flooding by setting a minimum interval, in seconds, for a repeating bird call to be logged. This flood filter also applies to SQL output.

Setting (**processingtime: true**) prints the time it took for BirdNET analysis to process a 3-second audio chunk. These values should range from 50ms to 550ms, depending on the hardware you are running BirdNET-Go on. As long as the processingtime is less than 1500ms, audio is processed quickly enough to keep up with real-time capture and analysis.

Setting (**audio export enabled: true**) saves audio clips containing identified detections to disk. The **type** setting picks the file format: **aac** (widest compatibility) and **opus** (best quality with the smallest files) are the recommended lossy formats; **flac** (recommended if you plan to post-process clips in external editors) and **wav** are lossless; **mp3** is discouraged. For ultrasonic bat captures above 48 kHz, **ultrasonictype** saves clips losslessly as **flac** (default) or **wav** because lossy formats cannot store ultrasonic content. See [Audio Formats](audio-formats.md) for full details and bitrate guidance. The default path for audio clip exports is **clips**, which is relative to the directory where BirdNET-Go is executed.

Setting (**log enabled: true**) saves the timestamp and common name of identified birds to a log file, which can be used as a chat log overlay in OBS.

```yaml
output:
  sqlite:
    enabled: true
    path: birdnet.db
  mysql:
    enabled: false
    username: birdnet
    password: secret
    database: birdnet
    host: localhost
    port: 3306
```

Enabling the SQLite option (**sqlite enabled: true**) allows real-time detection results to be stored in a SQLite database. The (**sqlite path**) setting determines the location of the SQLite database. By default, the location is birdnet.db in the directory where BirdNET-Go is executed.

Enabling the MySQL option (**mysql enabled: true**) allows real-time detection results to be stored in a MySQL or MariaDB database. Please note that if both SQLite and MySQL are set to enabled, only the SQLite output will be used.

MySQL and MariaDB are supported only in the LTS releases BirdNET-Go is tested with: MySQL 8.4 and 9.7, and MariaDB 10.11, 11.4, 11.8 or 12.3. MySQL Innovation releases and older releases such as MySQL 5.7, MySQL 8.0 and MariaDB 10.6 are not supported. See the [User Guide](guide.md) for details on creating the database.

## BirdWeather support

BirdNET-Go supports BirdWeather API for uploading captured audio clips and BirdNET results to birdweather.com. BirdNET-Go uploads the analysis window of the model that made the detection, at that model's sample rate: 3 seconds for BirdNET v2.4, 5 seconds for BirdNET v3.0, BirdNET+ v3.0 and Perch v2, and about half a second to one second for the bat models.

For Birdweather API access you need a token which can be requested by email from tim@birdweather.com. You can use following template for token request

```text
Hi, Tim, and thank you so much for BirdWeather.com!

Below is the information I would like to use to request a BirdWeather ID

Latitude=
Longitude=
City= [ City ]
State= [ State ]
Country= [ Country ]


Thank you so much!
[ Your Name ]

Disclaimer: By requesting this BirdWeather ID, I acknowledge that my location
and recording data will be made public.
```
