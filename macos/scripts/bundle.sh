#!/bin/sh
# Builds the app in release mode and wraps it into macos/build/Kalico.app,
# signed with the "Apple Development" certificate the Makefile uses (so macOS
# keeps its permissions across builds), or ad hoc without one.
set -eu

macos=$(cd "$(dirname "$0")/.." && pwd)
app="$macos/build/Kalico.app"
version=$(git -C "$macos" describe --tags --always --dirty 2>/dev/null || echo dev)

swift build --package-path "$macos" -c release --product KalicoApp
bin=$(swift build --package-path "$macos" -c release --show-bin-path)

rm -rf "$app"
mkdir -p "$app/Contents/MacOS" "$app/Contents/Resources"
cp "$bin/KalicoApp" "$app/Contents/MacOS/Kalico"
cat > "$app/Contents/Info.plist" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>CFBundleIdentifier</key>
	<string>com.jobengine.kalico</string>
	<key>CFBundleName</key>
	<string>Kalico</string>
	<key>CFBundleDisplayName</key>
	<string>Kalico</string>
	<key>CFBundleExecutable</key>
	<string>Kalico</string>
	<key>CFBundlePackageType</key>
	<string>APPL</string>
	<key>CFBundleShortVersionString</key>
	<string>$version</string>
	<key>CFBundleVersion</key>
	<string>$version</string>
	<key>LSMinimumSystemVersion</key>
	<string>26.0</string>
	<key>LSApplicationCategoryType</key>
	<string>public.app-category.productivity</string>
	<key>NSHighResolutionCapable</key>
	<true/>
</dict>
</plist>
EOF

sign_id=${SIGN_ID-$(security find-identity -v -p codesigning 2>/dev/null | awk -F'"' '/Apple Development/ {print $2; exit}')}
if [ -n "$sign_id" ] && codesign --force --sign "$sign_id" --identifier com.jobengine.kalico "$app" 2>/dev/null; then
	echo "signed with $sign_id"
else
	codesign --force --sign - --identifier com.jobengine.kalico "$app"
	echo "signed ad hoc"
fi
codesign --verify --strict "$app"
echo "$app"
