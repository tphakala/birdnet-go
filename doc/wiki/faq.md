# Frequently Asked Questions

Common questions, problems, and fixes for BirdNET-Go. For step-by-step guides see the [Installation Guide](installation.md), [Recommended Hardware](hardware.md), [Audio Formats](audio-formats.md), [RTSP Troubleshooting](rtsp-troubleshooting.md), [Detection Pipeline](detection-pipeline.md), and [Remote Access / Cloudflare Tunnel](cloudflare_tunnel_guide.md).

If your problem isn't covered here, generate a support dump from **Settings > Support** (it bundles your config and logs) and open a [discussion](https://github.com/tphakala/birdnet-go/discussions) or [issue](https://github.com/tphakala/birdnet-go/issues).

## Read this first: a few things that explain most problems

These come up again and again, so they are worth knowing before anything else:

- **Run `install.sh` as your normal user, never with `sudo`.** Running the installer as root creates a second, separate instance under `/root/birdnet-go-app` while your real data stays under `~/birdnet-go-app`. This is the single most common cause of "an update deleted my settings/history". Nothing was deleted; you were just looking at a fresh root install. Re-run the installer as your normal user and your data is there.
- **Use a single mono microphone (or a mono stream).** Stereo audio does not improve detection and can hurt it. A mono mic is recommended for both local capture and RTSP.
- **Set your location (latitude/longitude).** The range filter needs coordinates. Without them, rarity is wrong (everything shows "very rare") and out-of-range species slip into your detections.
- **Settings hot-reload.** Almost all settings now take effect immediately without a restart. If a setting change does not seem to apply, you are probably on an older build; update to the latest nightly.
- **The "Active/Current Species" list is a prediction, not your detections.** The range-filter species list is a separate location prediction from the live detection pipeline. A strange or empty species count does **not** mean detection is broken; your detections can be flowing normally while the prediction list is just misconfigured.

## Installation and updates

### How do I update BirdNET-Go? Will I lose my data?

Re-run `install.sh` as your normal user and choose **"Check for updates"** (option 1). It pulls the latest image and restarts; it does not touch your database or config. The only destructive option is "Fresh installation", which warns you and requires typing `yes`. Again: never run the installer with `sudo`.

### My detection history is empty after an update

The app opened a fresh, empty database instead of your real one. Your old detections are still in `birdnet.db`, do not delete it. This is usually caused by the data directory not being where the app expected (often the sudo-vs-normal-user issue above). Run the [Database Doctor](https://github.com/tphakala/birdnet-go/wiki/Database-Doctor): diagnose, then `--fix` (it backs up the DB first).

### Does install.sh work on macOS?

No. `install.sh` supports Debian, Ubuntu, and Raspberry Pi OS only. Use a manual binary install on macOS (see the [Installation Guide](installation.md)).

### install.sh fails on WSL ("requires systemd" or "Docker cannot be accessed")

Two things trip people up under WSL. First, the installer manages BirdNET-Go as a systemd service, so systemd has to be the init system (PID 1). Enable it by adding a `[boot]` section with `systemd=true` to `/etc/wsl.conf`, then run `wsl --shutdown` from Windows and reopen the distro. Second, "Docker cannot be accessed by user" means the `docker info` check failed, usually because your user isn't in the `docker` group yet (group changes need a fresh login, and on WSL that means another `wsl --shutdown`) or the Docker service isn't running (`sudo systemctl enable --now docker`). The full step-by-step is in [Troubleshooting install.sh](installation.md#troubleshooting-installsh).

Worth knowing: BirdNET-Go also runs natively on Windows with no Docker and no WSL, so if WSL is more hassle than it's worth, just download the Windows archive from the [releases page](https://github.com/tphakala/birdnet-go/releases) and run `birdnet-go.exe`.

### I installed as root. How do I move to a normal user without losing data?

Run `install.sh` as your normal user; it detects the root install and offers to migrate it automatically. After migrating, the old `/root/birdnet-go-app` is left in place so you can verify, which makes the installer keep re-offering migration. Once you have confirmed everything works, remove it:

```bash
sudo rm -rf /root/birdnet-go-app
```

### Are the DietPi packages official?

No. DietPi packaging is maintained by the DietPi project, not here.

### Should my Docker Compose, Portainer or Unraid install use host or bridge networking?

For a new Linux install that does not use `install.sh`, use host networking (`Docker/docker-compose.host.yml`, the Portainer host network template, the Unraid host template (best effort, untested on real Unraid), or `docker run --network host`): multicast reaches the app directly, with no host socket mounts needed. Bridge networking remains supported, and existing installs are never switched automatically. `install.sh` keeps using bridge networking. Details, caveats and an optional migration checklist are in the [Docker Compose Guide](docker_compose_guide.md#choosing-a-network-mode).

### Why are my times shown in UTC (or the wrong timezone)?

BirdNET-Go displays times in the timezone of the server/container it runs in, not your browser's. The `install.sh` setup sets this for you; for manual Docker or Docker Compose deployments you need to set `TZ` yourself (e.g. `TZ=America/New_York` in the container environment). On a native/systemd install, set the host timezone with `sudo timedatectl set-timezone Area/City`. There is no per-viewer browser conversion, so a UTC container shows UTC to everyone.

## Microphones and sound cards

### My USB sound card stops working after a reboot (I have to reselect it every time)

Linux assigns ALSA card numbers in USB enumeration order at boot, so a USB mic can come up under a different card number on different boots. Recent BirdNET-Go builds match USB sound cards by stable USB hardware identity (bus path or `vendor:product:serial`) so the saved selection survives reboots; update to a current build and reselect the card once.

If you are on an older build, or have identical USB sound cards without unique serial numbers, pin the card to a fixed ALSA index on the host. Find the USB IDs with `lsusb`, then create `/etc/modprobe.d/alsa-birdnet.conf`:

```
options snd-usb-audio index=0 vid=0x16d0 pid=0x06f3
```

(Replace the IDs with yours; drop `vid`/`pid` if it is your only USB sound card.) Then `sudo update-initramfs -u`, reboot, and reselect the card once. Host-level pinning carries into the Docker container through `--device /dev/snd`.

### I can't add an audio device, the Save button stays greyed out

Fill in the **Name** field for the source. Save stays disabled until the source has a name.

### Which microphone should I use?

See [Recommended Hardware](hardware.md) for general setups and [Ultrasonic Microphones](ultrasonic-microphones.md) for bat detection options. Popular community choices: a Clippy/Primo EM272 capsule on a cheap USB sound card for birds, and an AudioMoth (in USB-mic firmware), Dodotronic UltraMic, Vleermic 384kHz, or a 192 kHz XLR setup for bats and ultrasonic work. Keep the mic out of direct rain and protect it from insects; the AudioMoth case is splashproof, not waterproof.

### Can I save recordings to an external USB drive?

Yes. Set an absolute path in **Settings > Audio > Recording** (**File Settings > Clips Folder**, e.g. `/mnt/usb/birds/`). Because install.sh runs BirdNET-Go in a container, you must also mount the drive on the host and bind-mount it into the container's systemd service (`sudo systemctl edit birdnet-go.service --full`, add `-v /mnt/usb:/mnt/usb`), then make sure the mount is writable by UID 1000.

### Which audio format should I use for saved clips?

Avoid **MP3**: it is an older format with lower audio quality than AAC and Opus at the same bitrate (**System > Health** reports a warning when MP3 clip export is enabled). Instead choose based on how you use the clips:

- **AAC (`.m4a`):** Best general-purpose lossy choice with the widest compatibility across browsers, phones, and players (default in `install.sh`).
- **Opus (`.opus`):** Best audio quality with the smallest file sizes.
- **FLAC (`.flac`):** Recommended if you plan to post-process clips in external audio editors or use them for training; lossless compression preserves the captured audio without lossy artifacts, with smaller files than WAV.
- **WAV (`.wav`):** Uncompressed lossless PCM; largest files.
- **Bat / ultrasonic recordings (above 48 kHz):** Only **FLAC** (default) and **WAV** are supported via `realtime.audio.export.ultrasonictype`, because lossy formats cannot store ultrasonic content.

See [Audio Formats](audio-formats.md) for bitrate ranges, denoising notes, and input format details.

## RTSP cameras and streams

See [RTSP Troubleshooting](rtsp-troubleshooting.md) for the full guide.

### My stream works in VLC but BirdNET-Go shows it as "Unknown" or "Unhealthy"

Most often one of:

- **Point BirdNET-Go at the camera's direct RTSP URL, not an ONVIF address.** ONVIF endpoints are not supported.
- Make sure the stream is reachable from inside the container, and prefer a mono audio stream.
- If your camera only exposes an awkward codec, transcode it to PCM with an intermediary like go2rtc or MediaMTX.

Restart BirdNET-Go after changing a source to force a fresh stream check.

### After an update my RTSP detections dropped to zero or the audio sounds slowed down

This was a regression affecting streams below 48 kHz and stereo streams. Update to the latest nightly. As a tell, **Settings > Audio** shows roughly double the expected data rate (about 188 KB/s instead of about 94 KB/s at 48 kHz) when a stereo stream is being misread as mono. The lasting fix is to send a true mono stream from a single mic; you can also force mono at the source with `-ac 1` in your streamer's FFmpeg command.

### My RTSP password has a `#` (or other special character) and won't save

Percent-encode reserved characters in the password: `#` becomes `%23`, `@` becomes `%40`, `:` becomes `%3A`, `/` becomes `%2F`, `%` becomes `%25`. Example: `rtsp://user:pa%23ss@host:554/stream`.

### My RTSP stream won't connect on an older system (FFmpeg 4.x)

If a stream that works elsewhere fails with errors like "Unable to open RTSP for listening" or "Cannot assign requested address", you're likely on FFmpeg 4.x (common on a native install on Debian 12 / older distros). FFmpeg 4.x needs `-stimeout` where 5.x uses `-timeout`. The simplest fix is to use the **Docker install**, which ships a current FFmpeg; on a native install, upgrade FFmpeg to 5.x or newer (and check you don't have a stale FFmpeg left over from an old custom repo).

### How do I stream audio from a Raspberry Pi (or ESP32) into BirdNET-Go?

The canonical recipe is FFmpeg plus MediaMTX on the Pi. Install FFmpeg, download the correct-architecture MediaMTX, and add a path that runs FFmpeg from your sound card to a local RTSP endpoint:

```yaml
paths:
  stream:
    runOnInit: ffmpeg -f alsa -ar 48000 -ac 1 -i default -acodec pcm_s16be -f rtsp -rtsp_transport tcp rtsp://localhost:8554/stream
    runOnInitRestart: yes
```

Point BirdNET-Go at `rtsp://<pi-ip>:8554/stream`. Prefer lossless PCM (`pcm_s16be` / L16 over RTSP) over lossy codecs like MP3 for better analysis quality, and use `-i hw:1,0` (find devices with `arecord -l`) if `default` doesn't work. There are also community ESP32 RTSP-mic firmware projects listed in the README.

## Models and detection (multi-model)

See [AI Models and Classifiers](models.md) for a model guide and hardware sizing, and [Detection Pipeline](detection-pipeline.md) for how audio flows through multiple models.

### What models are available and how do I use more than one?

BirdNET-Go ships with **BirdNET v2.4** (built-in, lightest model). From the in-app **Model Gallery** (**Settings > Analysis > Models**) you can install **BirdNET+ v3.0** (recommended for most users; requires BirdNET-Go `20261122` or later), **Google Perch v2** (a large multi-taxa model), **BattyBirdNET** (regional bat classifiers), and **BSG-BAT**. A Raspberry Pi 4B can comfortably run BirdNET+ v3.0 or Google Perch v2, and a Raspberry Pi 5 can run BirdNET v2.4, BirdNET+ v3.0, and Google Perch v2 simultaneously. After installing a model, follow the prompt or go to **Settings > Audio** to assign which models each source runs. One source can run several models, and detections of the same species from different models are merged, so cross-model agreement makes a detection more trustworthy.

### Should I run Perch on its own?

Running **Google Perch v2 alongside BirdNET+ v3.0 or BirdNET v2.4** on the same source is recommended. Perch produces lower confidence values, so running it alone gives far fewer detections unless you lower its confidence threshold (around `0.5` is a common starting point). Together, the models complement each other and cross-model agreement reduces false positives.

### I enabled Perch and now I get fewer detections, or rarity shows "very rare" for everything

Two common causes:

- You are likely running Perch with a threshold tuned for BirdNET (see above), run both models together.
- Rarity and the range filter need your location set. If everything shows "very rare" on a recent nightly even with location set, update, there was also a range-filtering bug around this. Perch's range filtering needs the BirdNET Geomodel: if you installed Perch before that shipped, **reinstall the Perch model** from the gallery (to fetch the geomodel) and restart.

### Perch or bat models won't load on a native (non-Docker) install

These extra models run on the ONNX Runtime. The simplest and recommended path is the **Docker install** (`install.sh`), which bundles everything the ONNX models need, and the container images are moving to an ONNX-only runtime. If a model won't load, the startup logs show a model-loading warning, and the range filter silently falls back (species counts then look wrong). Switching to the Docker install is the cleanest fix.

### My "Active Species" list is empty after switching models back to BirdNET 2.4

If you installed Perch (or v3) and later reverted to BirdNET 2.4, the range-filter config can still point at a geomodel that 2.4 can't use, so the Active Species list comes up empty and filtering effectively stops. Clear the three range-filter values in `config.yaml` and restart:

```yaml
birdnet:
  rangefilter:
    model: ""
    modelpath: ""
    labelspath: ""
```

2.4 then falls back to its built-in range filter and the list repopulates within a day. Your stored detections are not affected.

### How do I do bat detection?

Bats need an **ultrasonic-capable mic** (see [Ultrasonic Microphones](ultrasonic-microphones.md) for USB and XLR options) capturing at **96 kHz or higher** (192 kHz recommended for BattyBirdNET; 192 kHz minimum and 384 kHz recommended for BSG-BAT), and it is **Linux only** (high-rate exclusive sound-card mode). Install a regional BattyBirdNET model or BSG-BAT and assign it to that source. Bats only run at night by default, and clips with no bat-like ultrasonic activity (no ultrasonic energy, or only broadband clicks and rustling) are flagged **"Unlikely"**. Flagged detections are saved by default; turning on **Discard Unlikely Detections** in the bat settings drops them instead, and dropped detections cannot be recovered. Bat spectrograms render at the clip's own sample rate and show up to half of it (a 192 kHz clip shows 0 to 96 kHz, a 384 kHz clip 0 to 192 kHz), so you can check a call in the detection view. Bat clips above 48 kHz are always saved losslessly at their full sample rate using **FLAC** (default) or **WAV** (`realtime.audio.export.ultrasonictype`), since lossy formats cannot store ultrasonic content; see [Audio Formats](audio-formats.md). You can download a clip and open it in a tool like Audacity.

### Where did the Sensitivity and Overlap settings go?

They were intentionally removed from the UI. They are values that should be left at their defaults (sensitivity 1.0; overlap is adjusted automatically by the false-positive filter). They still exist in `config.yaml` if you really need them.

### The model download fails (e.g. Hugging Face is blocked here)

Point the downloads at a mirror. Go to **Settings > Analysis > Models > Download Source** and set the endpoint to `https://hf-mirror.com`, which serves the same path layout. It applies to the next download, so no restart is needed, and you can then install models from the gallery as normal. If you already set the `HF_ENDPOINT` environment variable for the Hugging Face Python tooling, BirdNET-Go picks that up automatically and you do not need to fill the field in.

A value that is not a valid `http` or `https` address is ignored and the default host is used instead; you will see a warning about it at startup.

Failing that, you can still install a model manually. The exact names matter: the folder must be `perch-v2`, the model file `perch_v2.onnx`, and a `perch_v2_labels.txt` alongside it (rename Hugging Face's `labels.txt`). Place the folder under your models directory (logged at startup as `models_dir=...`).

## Improving accuracy and reducing false positives

### How do I cut down on false detections?

In rough order of impact:

1. **Set your location** so the range filter restricts detections to locally plausible species.
2. **Enable the false-positive filter** (the "balanced" level is a good default). It requires a species to be detected several times within a short window before it is confirmed.
3. **Add persistent junk species to the exclude list** (Settings > BirdNET > Species). You can also bulk-delete existing junk detections from the Search page filtered by species.
4. **Don't use aggressive EQ.** The models were trained on unfiltered audio, so high-pass and band-reject filters distort the spectral signature and usually do more harm than good. The only safe uses are a narrow 50/60 Hz mains-hum notch or a gentle high-pass below ~200 Hz.

### The privacy filter isn't catching human speech

The privacy filter is limited by the model. The BirdNET model itself has poor human-speech recognition, so it can only do so much; this is a model limitation, not a BirdNET-Go bug. Perch V2 has human-speech classes and the privacy filter uses them. Among Perch V2 labels, only voiced sounds (speech, conversation, whispering, shouting, singing, laughter, crying, cheering, plus the `Homo sapiens` taxon) trigger it; its body and action labels such as coughing, breathing, clapping, footsteps or chewing do not, because they are not speech. All of BirdNET's `Human` classes still trigger it.

### A bird I can clearly hear isn't being detected

If it is a high-pitched bird (tits, robins, ~5-8 kHz) on a camera or low-bitrate stream, the audio codec may be cutting off the high frequencies. Watch the live spectrogram while the bird sings: if the top is blank, the stream isn't carrying those frequencies. For weak or near-zero detections on a local mic where confidence is uniformly low, the microphone or sound card is the most likely cause; check it before assuming a software problem.

## Performance and hardware

### CPU usage jumped after an update

A fix changed `birdnet.threads: 0` to mean "use all CPU cores" (it was previously single-threaded by accident). On many-core machines, or with BirdNET and Perch both loaded, that raises CPU use. Set an explicit thread count, e.g. `birdnet.threads: 4` in config or `BIRDNET_THREADS=4`. On a 2-core box use `1` to leave a core free. Perch is also simply heavier than BirdNET 2.4.

### Is a Raspberry Pi Zero 2 W enough?

It is marginal and RAM-limited; it cannot run the Perch or bat models, and is not recommended for new deployments. It works well as a dedicated RTSP mic feeding a Pi 4/5 that does the inference. If you do run it standalone, use Pi OS Lite, avoid RTSP/live streaming, and enable spectrogram pre-rendering. For sizing, run `birdnet-go benchmark` (rough BirdNET 2.4 throughput: Pi 4B ~6 inferences/s, Pi 5 ~11/s). See [Recommended Hardware](hardware.md).

## Migrating from BirdNET-Pi

### Can I import my BirdNET-Pi detection history?

Yes. BirdNET-Go includes an experimental built-in BirdNET-Pi importer under **System > Import / Export** for native Linux installs and container deployments (using an external media mount; see [External Media](external-media.md)). It reads your BirdNET-Pi `birds.db` SQLite database, tags imported detections with `birdnet-pi`, and skips duplicates automatically. The old standalone `BirdNET-Pi2Go` tool is abandoned and does **not** work with the current database schema.

### Tips for getting good accuracy after coming from BirdNET-Pi

The maintainer's recommended starting point: enable the false-positive filter at the **"balanced"** level, run Google **Perch alongside BirdNET** on the same source, keep the **dynamic threshold** enabled (you can raise its minimum to about `0.3`), set your **location**, and **avoid audio EQ**.

## Database

### Startup fails after an upgrade with a database/schema error

Use the [Database Doctor](https://github.com/tphakala/birdnet-go/wiki/Database-Doctor) to diagnose and `--fix` (it backs up first). Don't drop tables yourself, several hold real data, unless the startup error says tables in the enhanced database (v2) shape hold rows; then follow [Legacy startup and tables in the enhanced database shape](https://github.com/tphakala/birdnet-go/wiki/Database-Doctor#legacy-startup-and-tables-in-the-enhanced-database-shape).

### Which MySQL and MariaDB versions are supported?

Only the LTS releases BirdNET-Go is tested with: MySQL 8.4 and 9.7, and MariaDB 10.11, 11.4, 11.8 or 12.3. MySQL Innovation releases (such as 9.0 to 9.6), MariaDB rolling releases and older releases such as MySQL 5.7, MySQL 8.0 and MariaDB 10.6 are not supported. They are not tested, and problems that show up only on them will not be fixed, so upgrade the database server first. SQLite is the default and needs no server. Run `SELECT VERSION();` in the `mysql` or `mariadb` client to see which release you have, and create the database with the `utf8mb4` character set.

## Remote access, TLS, and authentication

### What's the recommended way to expose BirdNET-Go to the internet?

Put it behind a reverse proxy (or a [Cloudflare Tunnel](cloudflare_tunnel_guide.md)) that terminates TLS, and point the proxy at BirdNET-Go's plain HTTP port. Don't have BirdNET-Go handle certificates itself when it is behind a proxy.

### Behind my own reverse proxy, audio won't play or the live spectrogram is blank

Two proxy settings cause this:

- **Audio playback / clip seeking** needs HTTP Range requests, which don't survive gzip. **Disable gzip for the audio endpoints** (`/api/v2/audio/...`) in your proxy (nginx/Caddy/Cloudflare).
- **The live spectrogram and live feed** use Server-Sent Events, which must not be buffered. In nginx set `proxy_buffering off;` and `X-Accel-Buffering: no` for those routes. Cloudflare's proxy can also interfere with long-lived SSE connections.

### I log in but get bounced back to the login page (over plain HTTP)

Set `security.redirecttohttps: false` and restart. With it enabled, session cookies are marked `Secure`, and browsers refuse to store those over plain `http://`, so the session is dropped. Only keep it enabled when you are actually behind HTTPS.

### Basic-auth / OIDC questions

- A basic-auth change that doesn't take effect: update to the latest nightly (auth now reads live config); on older builds, restart.
- OIDC sign-in says the provider is not available (older builds: "no provider for openid-connect exists"): BirdNET-Go could not reach the provider's discovery document. The cause is printed in the console or container log and in `logs/security.log` as an `OIDC discovery failed` line. The **Issuer URL** is the provider's base URL, without `/.well-known/openid-configuration` (for example `https://auth.example.com/realms/myrealm`). Correct it and save: provider changes apply at once, with no restart. Discovery runs in the background and is retried for five minutes after startup or after a provider settings change. If it still fails once that time has passed and the settings are correct, restart BirdNET-Go when the provider is reachable. Requests to the provider time out after ten seconds. For a certificate error with a provider signed by a private certificate authority, see [OIDC identity provider with a private certificate authority](security.md#oidc-identity-provider-with-a-private-certificate-authority).
- **Let's Encrypt / AutoTLS** requires bridge networking (mapping host ports 80 and 443 to container ports 8080 and 8443; it cannot be used with host networking) and a publicly reachable domain set in `security.host` with `security.tlsMode: "autotls"`. For most setups, putting BirdNET-Go behind a reverse proxy or Cloudflare Tunnel is still simpler and recommended.

### I locked myself out of authentication

Run the `reset_auth.sh` script from the repo against your `config.yaml`; it backs up the config and disables the auth blocks so you can get back in and reconfigure.

### How do I get rid of the `:8080` in the URL?

Put a reverse proxy in front (it can serve on port 80/443 and proxy to 8080). install.sh binds port 80 for AutoTLS renewal, so you can't simply move the web port to 80 without conflict. With host networking (Docker Compose, Portainer, Unraid or `docker run --network host`), the app runs as a non-root user and cannot listen on port 80 at all, so a proxy on the same host forwards to `localhost:<WEB_PORT>` instead.

## Integrations and notifications

### My Home Assistant MQTT sensors stay "Unknown"

MQTT discovery messages are retained by the broker, so after updating you need to republish them: **Settings > Integrations > MQTT > Send Discovery** (or restart BirdNET-Go) once your streams are registered. MQTT TLS certificates (CA/client cert/key) are uploaded through that same MQTT settings page.

### Push notifications never arrive even though the test works

Update to the latest nightly (an old timeout bug made every push time out instantly). Also note BirdNET-Go's two-layer model: the **provider** (URL/template) lives in config, and an **alert rule** decides when to send. Built-in rules only ring the in-app bell by default, so open the rule and add a **Push** action. Use the "Bird detected" event for every detection, or "New species detected" for first-time only. For Discord, send a proper JSON embed template, not plain text lines.

### Can I embed the BirdNET-Go UI in a Home Assistant card?

Enable `AllowEmbedding`. If buttons/saving fail when framed, also allow your Home Assistant origin via CORS (`http.cors_allow_origin`).

## Spectrograms, clips, and the web UI

### Audio clips won't play in Chrome (but work in Safari/Firefox)

This was a server compression bug, update to the latest nightly. It is not a Cloudflare problem.

### Audio and spectrograms 404 after an upgrade, or spectrograms never generate

Update to the latest nightly (there were path-validation and Windows-specific spectrogram fixes). Make sure clip recording is enabled (**Settings > Audio > Recording**). If old clips are 404ing, they may be in a `data/2026/` folder instead of `data/clips/2026/`, move them under `clips/`.

### Dashboard search only finds scientific names

Update to the latest nightly and make sure you've upgraded to the v2 database schema (**System > Database**, the upgrade option only shows if you're still on the legacy schema).

### The setup wizard keeps reappearing

Update to the latest nightly. If it still loops, your `config.yaml` is likely corrupted, the UI falls back to the wizard when it can't read settings. Delete the corrupted `config.yaml` and re-run setup.

### A species disappeared from my dashboard

The main dashboard shows a limited number of species (30 by default) and is filtered to the current day. Increase the limit in the dashboard settings, or look under **Analytics > Species** with the period set to "All".

## Diagnostics and getting help

### How do I get help with a problem?

Generate a support dump from **Settings > Support** (it bundles your config and logs, and uploads independently of the telemetry setting). Reference it in a [discussion](https://github.com/tphakala/birdnet-go/discussions) or [issue](https://github.com/tphakala/birdnet-go/issues). If the upload times out on a Pi (large logs), stop your audio streams first or rotate the log, then try again, it often completes in the background despite the UI error.

### Can BirdNET-Go batch-analyze my existing audio files?

No, it is built for real-time stream and sound-card analysis. For offline file analysis use the companion tool **[birda](https://github.com/tphakala/birda)** (or **birda-gui**), which uses the same models.

### How do I back up my data?

Use the SQLite backup button under **System > Database**, or configure scheduled backups via `backup.enabled` and `backup.schedules` in `config.yaml` (see [Configuration Reference](configuration-reference.md)). You can also copy your data directory while running (SQLite's WAL mode allows consistent reads). For `install.sh` setups that is `~/birdnet-go-app/data/`; back up the `.db` files plus `config.yaml`.
