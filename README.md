# Tablet Speaker

Use an old Android tablet as a speaker for a Windows PC, over Wi-Fi or a USB cable.

Written for a Galaxy Tab A 10.5 (SM-T590, Android 10); it should run on any Android 7.0+ device.

- **`android/`** is the tablet app. It listens for audio and plays it, including with the screen off.
- **`pc/`** is the Windows program. It captures whatever Windows is playing (WASAPI loopback) and sends it to the tablet.

Ready-made `TabletSpeaker.apk` and `TabletSpeaker.exe` are on the [Releases](../../releases) page.

> **Status:** early. The network protocol is tested end to end, but the Windows capture and the Android playback have had little testing on real hardware.

## Install on the tablet (once)

1. Copy `TabletSpeaker.apk` to the tablet.
2. Open it from the Files app and allow installing from that app when Android asks.
   Play Protect may warn about an unknown developer; choose "Install anyway".

With adb: `adb install -r TabletSpeaker.apk`

## Everyday use

1. Open **Tablet Speaker** on the tablet. It turns itself on.
2. Run `TabletSpeaker.exe` on the PC. The first time, Windows may ask whether to allow it on the network; allow it for private networks.
3. Play something. Close the PC window to stop.

Loudness is the tablet's volume buttons.

The PC's own speakers keep playing too, because the program copies the sound rather than redirecting it. Turn them down, or set Windows to an output you are not listening to; the program follows whatever output Windows is set to.

## Wi-Fi

The PC and tablet must be on the same network. The PC finds the tablet with a broadcast. If that fails, pass the address shown in the app:

```
TabletSpeaker.exe -ip 192.168.1.50
```

## USB cable

The cable route goes through `adb`, so it needs USB debugging:

1. Tablet: Settings > About tablet > Software information, tap **Build number** seven times. Then Settings > Developer options > turn on **USB debugging**.
2. PC: `adb.exe` must be on the `PATH`, next to `TabletSpeaker.exe`, or in the usual Android SDK `platform-tools` folder. Otherwise pass `-adb C:\path\to\adb.exe`.
3. Plug in the cable and accept the "Allow USB debugging?" prompt on the tablet.

When the cable is in, the program uses it automatically; otherwise it uses Wi-Fi. Force one with `-usb` or `-wifi`. In the app, choose **Low delay** when on USB.

## If the sound stutters

Pick **Extra smooth** in the app. The app shows a dropout count while playing.

## How it works

Both transports use port 48123 and the same packets:

| Bytes | Meaning |
| --- | --- |
| `TSP1` | magic |
| type | 0 discover, 1 hello + device name, 2 audio, 3 ping |
| audio only | sequence (u32), sample rate (u32), channels (u8), then 16-bit little-endian PCM |

Over Wi-Fi the packets are UDP. Over USB they travel on a TCP connection made through `adb forward`, each prefixed with its length (u16, big-endian).

The tablet keeps a small buffer (40, 90 or 220 ms depending on the delay setting) and skips ahead if it falls behind the PC's clock.

## Building

**PC program** (Go 1.24+, no dependencies):

```
cd pc
GOOS=windows GOARCH=amd64 go build -trimpath -o TabletSpeaker.exe .
```

**Tablet app:** the app has no dependencies beyond the Android SDK, so it builds without Gradle. `android/build.sh` runs `aapt2`, `javac`, `d8` and `apksigner` from an installed SDK (platform 29, any recent build-tools). The released APK is signed with a debug key.

## License

MIT. See [LICENSE](LICENSE).
