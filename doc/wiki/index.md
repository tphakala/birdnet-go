# BirdNET-Go Documentation

Welcome to the BirdNET-Go documentation. This index will help you navigate through all available resources for installing, configuring, and using BirdNET-Go.

## Powered by BirdNET

BirdNET-Go is an independent project and is not BirdNET. It is powered by [BirdNET](https://birdnet.cornell.edu/) models developed by the [BirdNET team](https://github.com/birdnet-team) at the K. Lisa Yang Center for Conservation Bioacoustics at the Cornell Lab of Ornithology in collaboration with Chemnitz University of Technology.

## Getting Started

- [Frequently Asked Questions](faq.md) - Common questions, problems, and quick fixes
- [BirdNET-Go Guide](guide.md) - Overview and basic concepts
- [Installation Guide](installation.md) - Comprehensive installation instructions for all methods
- [AI Models and Classifiers](models.md) - Guide to BirdNET+ v3.0, Google Perch v2, BirdNET v2.4, bat models, and hardware sizing
- [Recommended Hardware](hardware.md) - Hardware recommendations for optimal performance
- [Ultrasonic Microphones](ultrasonic-microphones.md) - USB and XLR ultrasonic microphone options and audio interfaces for bat detection
- [Audio Formats](audio-formats.md) - Supported clip and input formats, recommendations, and ultrasonic bat settings

## Installation Methods

- [Docker Installation (Linux)](installation.md#recommended-method-installsh-linux) - Using the automated `install.sh` script
- [Docker Compose Installation](docker_compose_guide.md) - Setting up BirdNET-Go with Docker Compose or Portainer (host networking recommended for new installs)
- [Manual Docker Installation](installation.md#manual-docker-installation-advanced-linux-only) - Advanced Docker setup
- [Manual Binary Installation](installation.md#manual-binary-installation-all-platforms) - Windows, macOS, and Linux binary installation

**Note**: Docker images are available from both [GitHub Container Registry](https://github.com/tphakala/birdnet-go/pkgs/container/birdnet-go) and [Docker Hub](https://hub.docker.com/r/tphakala/birdnet-go).

## Advanced Features

- [External Media (USB, SD, File Shares)](external-media.md) - Mounting removable and network storage for import and backup
- [Detection Pipeline Architecture](detection-pipeline.md) - How audio flows through multi-model inference, filtering, and action dispatch
- [ONNX Runtime Installation](onnx-runtime-installation.md) - Installing the default inference backend library for native/binary installs
- [OpenVINO Acceleration](openvino-acceleration.md) - Enabling Intel iGPU offload and OpenVINO CPU acceleration on containers and native installs
- [BirdNET Detection Pipeline](guide.md#birdnet-detection-pipeline) - Understanding how settings affect detections
- [BirdNET Range Filter](guide.md#birdnet-range-filter) - Location and time-based species filtering
- [Training a Custom Classifier](training-a-custom-classifier.md) - Training and using a custom classifier model
- [Web Dashboard](guide.md#web-dashboard) - Using the visualization dashboard
- [Species Guide](species-guide.md) - Offline species enrichment (taxonomy, common names, reference links), similar-species comparison, and per-species notes
- [Remote Internet Access](cloudflare_tunnel_guide.md) - Exposing BirdNET-Go to the internet securely
- [Weather Integration](guide.md#weather-integration) - Connecting to weather data providers
- [Audio Processing](guide.md#audio-processing) - Advanced audio processing capabilities
- [Deep Detection](guide.md#deep-detection) - Improving detection reliability
- [Live Audio Streaming](guide.md#live-audio-streaming) - Streaming audio from the web interface
- [Species-Specific Settings](guide.md#species-specific-settings) - Customized detection rules for specific species

## Integration & Security

- [Push Notifications](guide.md#push-notifications) - Discord, Telegram, Slack, and 20+ services
- [Discord Setup Guide](guide.md#discord-setup-guide) - Step-by-step Discord webhook configuration with rich embeds
- [MQTT Integration](guide.md#integration-options) - Connecting to IoT systems
- [BirdWeather API](guide.md#integration-options) - Sharing data with BirdWeather.com
- [Security Guide](security.md) - Authentication, TLS, OIDC/SSO, and hardening
- [Authentication](cloudflare_tunnel_guide.md#enabling-authentication) - Securing your BirdNET-Go instance
- [Cloudflare Tunnel Setup](cloudflare_tunnel_guide.md) - Detailed guide for secure internet access

## Privacy & Telemetry

- [Error Tracking & Telemetry](telemetry.md) - Optional privacy-first error tracking system
- [Privacy & Data Collection](telemetry-privacy.md) - Detailed privacy information and data protection
- [Telemetry Setup Guide](telemetry-setup.md) - Step-by-step configuration instructions

## Troubleshooting & Support

- [Frequently Asked Questions](faq.md) - Common questions, problems, and quick fixes
- [Database Doctor](database-doctor.md) - Diagnosing and repairing database issues
- [install.sh Troubleshooting](installation.md#troubleshooting-installsh) - Fixing installer failures (systemd, Docker access, WSL)
- [RTSP Troubleshooting](rtsp-troubleshooting.md) - Comprehensive guide for RTSP camera issues and configuration
- [Docker Troubleshooting](guide.md#docker-installation-troubleshooting) - Resolving common Docker issues
- [Support Script](guide.md#support-script) - Generating diagnostic information
- [Reporting Issues](guide.md#reporting-issues) - How to effectively report bugs

## Reference

- [Configuration Reference](configuration-reference.md) - Complete reference of every `config.yaml` setting with types and descriptions (auto-generated from source)
- [Non-Bird Species List](non-bird-species.md) - Complete list of non-bird species detected by BirdNET
- [Command Line Interface](guide.md#command-line-interface) - Available commands and options
- [Detection Pipeline Flow](guide.md#birdnet-detection-pipeline) - How settings interact and affect detection results
- [Range Filter Commands](guide.md#inspection-and-debugging) - CLI commands for inspecting range filter results
- [Supported Languages](guide.md#supported-languages-for-species-labels) - Language options for species labels
- [Log Rotation](guide.md#log-rotation) - Managing log files
- [Building from Source](building.md) - Compiling BirdNET-Go and setting up a development environment
