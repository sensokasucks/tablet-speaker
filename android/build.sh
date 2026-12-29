#!/bin/bash
# Builds TabletSpeaker.apk without Gradle: aapt2 -> javac -> d8 -> apksigner.
#
# Needs a JDK and an Android SDK with platform 29 and a build-tools version:
#   ANDROID_HOME=/path/to/sdk BUILD_TOOLS=34.0.0 ./build.sh
#
# Note: this script has not been run as written. The released APK was built
# with the same steps using standalone copies of the same tools.
set -e
cd "$(dirname "$0")"
: "${ANDROID_HOME:?set ANDROID_HOME to your Android SDK folder}"
BT="$ANDROID_HOME/build-tools/${BUILD_TOOLS:?set BUILD_TOOLS, e.g. 34.0.0}"
PLATFORM="$ANDROID_HOME/platforms/android-29/android.jar"
KEYSTORE="${KEYSTORE:-$HOME/.android/debug.keystore}"

rm -rf out
mkdir -p out/classes out/dex
"$BT/aapt2" compile --dir res -o out/res.zip
"$BT/aapt2" link -o out/unsigned.apk -I "$PLATFORM" --manifest AndroidManifest.xml out/res.zip
javac --release 8 -cp "$PLATFORM" -d out/classes src/com/tabletspeaker/*.java
"$BT/d8" --release --min-api 24 --lib "$PLATFORM" --output out/dex $(find out/classes -name '*.class')
(cd out/dex && zip -q ../unsigned.apk classes.dex)
"$BT/zipalign" -f 4 out/unsigned.apk out/aligned.apk
"$BT/apksigner" sign --ks "$KEYSTORE" --ks-pass pass:android --out out/TabletSpeaker.apk out/aligned.apk
echo "Built out/TabletSpeaker.apk"
