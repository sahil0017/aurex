#!/bin/sh
# Builds build/AUREX.app. Needs Go and Apple's Command Line Tools, not Xcode.
#   ./build.sh          build the app
#   ./build.sh test     test the part that talks to the database
#   ./build.sh snapshot DB OUT   save pictures of every page, showing the database DB
set -eu
cd "$(dirname "$0")"

sdk() {
	# From macOS 27, SwiftUI needs compiler plug-ins that only come with Xcode. An
	# older SDK does not, and what it builds runs on newer systems.
	dir=$(xcode-select -p)
	case $dir in
	*CommandLineTools*)
		for v in 26.5 26.4 26.2 26.1 26 15.5 15.4 15.2 15 14.5; do
			if [ -d "$dir/SDKs/MacOSX$v.sdk" ]; then
				echo "$dir/SDKs/MacOSX$v.sdk"
				return
			fi
		done ;;
	esac
	xcrun --sdk macosx --show-sdk-path
}

SDK=$(sdk)
swift() {
	xcrun --sdk "$SDK" swiftc -swift-version 5 -target "$(uname -m)-apple-macos14.0" "$@"
}

mkdir -p build
(cd ../.. && go build -trimpath -ldflags="-s -w" -o ui/macos/build/aurex-cli ./cmd/aurex-cli)

if [ "${1:-}" = test ]; then
	swift -o build/tests Core/*.swift Tests/main.swift
	exec build/tests "$PWD/build/aurex-cli"
fi

NAME=AUREX
MODE="-O"
SOURCES=""
if [ "${1:-}" = snapshot ]; then
	NAME=Snapshot
	MODE="-Onone -j 6 -D SNAPSHOT"
	SOURCES=Tests/Snapshot.swift
fi
# Put together elsewhere: in a folder synced by iCloud, macOS marks apps in a way that
# prevents signing.
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT
APP=$WORK/$NAME.app
mkdir -p "$APP/Contents/MacOS" "$APP/Contents/Resources"
# shellcheck disable=SC2086
swift $MODE -parse-as-library -o "$APP/Contents/MacOS/AUREX" Core/*.swift App/*.swift $SOURCES
cp build/aurex-cli "$APP/Contents/MacOS/"
cp Resources/Info.plist "$APP/Contents/"
if [ "$NAME" = Snapshot ]; then
	# Its settings are kept apart from the real app's.
	plutil -replace CFBundleIdentifier -string dev.aurex.snapshot "$APP/Contents/Info.plist"
fi
cp Resources/Sample.aql "$APP/Contents/Resources/"
if [ ! -f build/AUREX.icns ]; then
	swift -o build/icon Resources/icon.swift
	build/icon build/AUREX.iconset
	iconutil -c icns -o build/AUREX.icns build/AUREX.iconset
fi
cp build/AUREX.icns "$APP/Contents/Resources/"
codesign --force --sign - "$APP/Contents/MacOS/aurex-cli"
codesign --force --sign - "$APP"
rm -rf "build/$NAME.app"
ditto "$APP" "build/$NAME.app"
echo "built $PWD/build/$NAME.app"
if [ "${1:-}" = snapshot ]; then
	# In two halves at once, the second on a copy.
	rm -rf "$2.second"
	cp -R "$2" "$2.second"
	AUREX_DB=$2 AUREX_OUT=$3 "build/$NAME.app/Contents/MacOS/AUREX" &
	first=$!
	AUREX_PART=2 AUREX_DB=$2.second AUREX_OUT=$3 "build/$NAME.app/Contents/MacOS/AUREX"
	wait "$first"
fi
