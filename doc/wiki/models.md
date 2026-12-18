# AI Models and Classifiers

BirdNET-Go ships with **BirdNET v2.4** built in and includes an in-app **Model Gallery** (**Settings > Analysis > Models**) where you can install additional audio classifiers such as **BirdNET+ v3.0**, **Google Perch v2**, **BattyBirdNET**, and **BSG-BAT**.

All classifiers are peers: you can run a single classifier on an audio source or run several in parallel for cross-model confirmation.

## Quick Comparison

| Classifier                 | Availability         | Coverage                                                                     | Window / Rate | Recommended For                                                      |
| -------------------------- | -------------------- | ---------------------------------------------------------------------------- | ------------- | -------------------------------------------------------------------- |
| **BirdNET+ v3.0**          | Model Gallery add-on | 11,709 species (birds, amphibians, insects, mammals) + 16 non-animal classes | 5 s / 32 kHz  | **Recommended for most users** (requires BirdNET-Go `20261122`+)     |
| **Google Perch v2**        | Model Gallery add-on | 14,795 species (birds, insects, amphibians, mammals)                         | 5 s / 32 kHz  | Broad multi-taxa coverage and cross-model confirmation               |
| **BirdNET v2.4**           | Built-in             | 6,522 bird species                                                           | 3 s / 48 kHz  | Lightest option; lower-powered hardware or peer model in multi-model |
| **BattyBirdNET**           | Model Gallery add-on | 11 regional bat models                                                       | Ultrasonic    | Bat detection at 96 kHz+ (192 kHz recommended)                       |
| **BSG-BAT** (experimental) | Model Gallery add-on | 21 European bat species                                                      | Ultrasonic    | European bat detection at 192 kHz+ (384 kHz recommended)             |

## BirdNET+ v3.0 (Recommended)

**Requires BirdNET-Go `20261122` or later.**

**BirdNET+ v3.0** is the recommended classifier for most users. It is a significantly more advanced model than legacy BirdNET v2.4, covering 11,709 wildlife species (birds and other fauna) plus 16 non-animal sound classes under the Apache-2.0 license.

- **Global and regional models:** Available in the Model Gallery as a global model and 44 regional models. Picking the regional model for your area reduces memory and CPU usage while keeping full coverage of local species.
- **Automatic range filtering:** Installing BirdNET+ v3.0 automatically installs **BirdNET Geomodel v3.0** (12,012 species) so location-based species filtering works out of the box once your coordinates are set.
- **Hardware note:** Because BirdNET+ v3.0 is much more demanding than BirdNET v2.4, devices less powerful than a Raspberry Pi 4 may struggle to run it. A Raspberry Pi 4B handles it comfortably.

## Google Perch v2

**Google Perch v2** (by Google Research, Apache-2.0 license) is a large multi-taxa classifier available as an installable add-on from the Model Gallery. It covers approximately 14,795 species across birds, insects, amphibians, and mammals, with both global and regional models available.

- **Automatic range filtering:** Installing Google Perch v2 automatically installs **BirdNET Geomodel v3.0**.
- **Confidence scores and pairing:** Perch v2 naturally outputs lower confidence values than BirdNET v2.4. It works best paired with **BirdNET+ v3.0** and/or **BirdNET v2.4** on the same audio source so cross-model agreement strengthens valid detections and filters out false positives. If you run Perch v2 on its own, enable its per-model threshold under **Settings > Analysis > Detection** and lower it (around `0.5` is a common starting point).
- **Privacy filter:** Perch v2 includes voiced human-speech classes that improve BirdNET-Go's human-voice privacy filter.

## BirdNET v2.4

**BirdNET v2.4** (CC-BY-NC-SA-4.0) is built into BirdNET-Go and covers 6,522 bird species. It is the lightest classifier and requires the least CPU and memory. It remains useful on modest hardware or alongside BirdNET+ v3.0 and Google Perch v2 for multi-model consensus.

## Bat Classifiers

For ultrasonic bat detection (Linux with an ultrasonic-capable microphone), the Model Gallery provides **BattyBirdNET** (11 regional models; 96 kHz minimum, 192 kHz recommended) and **BSG-BAT** (experimental, 21 European bat species; 192 kHz minimum, 384 kHz recommended). See [Ultrasonic Microphones](ultrasonic-microphones.md) and [Audio Formats](audio-formats.md) for setup details.

## Hardware Sizing and Multi-Model Capacity

- **Raspberry Pi 4B** (2 GB RAM minimum, 4 GB recommended): Comfortably runs one of the larger classifiers (**BirdNET+ v3.0** or **Google Perch v2**) with ease.
- **Raspberry Pi 5** (4 GB RAM recommended): Can run all three wildlife classifiers (**BirdNET v2.4**, **BirdNET+ v3.0**, and **Google Perch v2**) simultaneously.
- **Devices less powerful than a Raspberry Pi 4:** May struggle with BirdNET+ v3.0 and Google Perch v2 due to higher CPU and memory demands compared to BirdNET v2.4. Note that Raspberry Pi 3 and Pi Zero are no longer supported.
- **Regional models:** For both BirdNET+ v3.0 and Google Perch v2, choosing your regional model in the Model Gallery uses less RAM and runs faster than the global model.

See [Recommended Hardware](hardware.md) for full system sizing and [OpenVINO Acceleration](openvino-acceleration.md) for offloading inference on Intel CPUs and GPUs.

## Installing and Enabling Models

1. Open **Settings > Analysis > Models** in the web UI.
2. Select a classifier (for example **BirdNET+ v3.0** or **Google Perch v2**), pick the regional build matching your location (or the global model), and install it.
3. Follow the guided setup prompt after installation to enable the classifier on all audio sources or on specific sound cards and RTSP streams. You can change per-source model assignments anytime under **Settings > Audio**.
4. Adjust per-model confidence thresholds if needed under **Settings > Analysis > Detection**.

When multiple classifiers run on the same audio source, detections of the same species are merged automatically and each model's match score appears in the Detection Details view.

## Model Attribution

- **BirdNET v2.4**, **BirdNET+ v3.0**, and **BirdNET Geomodel v3.0** are developed by the [BirdNET team](https://github.com/birdnet-team) at the K. Lisa Yang Center for Conservation Bioacoustics at the Cornell Lab of Ornithology in collaboration with Chemnitz University of Technology ([BirdNET](https://birdnet.cornell.edu/)).
- **Google Perch v2** is developed by Google Research.
- **BattyBirdNET** is by Richard D. Zinck (R.D. Zinck); **BSG-BAT** is by the BSG-BAT team.
