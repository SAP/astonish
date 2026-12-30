#!/usr/bin/env bash
# Regenerates every desktop app icon from the Astonish logo
# (images/astonish-logo-only.svg): the robot, purple on a white tile, at the
# same size for every format.
#
#   bash desktop/scripts/build-app-icon.sh
#
# Writes into desktop/src-tauri/icons:
#   AppIcon.icon/   Icon Composer source (white fill + the robot layer)
#   Assets.car      compiled from AppIcon.icon by actool (Xcode 26 or later).
#                   macOS 26+ draws this icon; with only an .icns it treats
#                   the app as a legacy icon and draws it soft and glowing.
#   icon.icns, icon.ico, *.png   from a full-square 1024 px render (tauri icon),
#                   for older macOS, Windows and Linux.
# The compiled Assets.car is committed, so builds (and CI) need no Xcode.
# Requires: rsvg-convert, python3 with Pillow, xcrun actool >= 26, npx tauri.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
ICONS="$ROOT/desktop/src-tauri/icons"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

# Width of the robot on the 1024 px square (the macOS tile is the whole square).
ROBOT_WIDTH="${ROBOT_WIDTH:-895}"

rsvg-convert -w 2000 "$ROOT/images/astonish-logo-only.svg" -o "$TMP/logo.png"
python3 - "$TMP" "$ROBOT_WIDTH" <<'PY'
import sys
from PIL import Image
tmp, w = sys.argv[1], int(sys.argv[2])
logo = Image.open(f"{tmp}/logo.png").convert("RGBA")
h = round(w * logo.height / logo.width)
logo = logo.resize((w, h), Image.LANCZOS)
pos = ((1024 - w) // 2, (1024 - h) // 2)
layer = Image.new("RGBA", (1024, 1024), (0, 0, 0, 0))
layer.alpha_composite(logo, pos)
layer.save(f"{tmp}/robot.png")
full = Image.new("RGBA", (1024, 1024), (255, 255, 255, 255))
full.alpha_composite(logo, pos)
full.save(f"{tmp}/full.png")
PY

rm -rf "$ICONS/AppIcon.icon"
mkdir -p "$ICONS/AppIcon.icon/Assets"
cp "$TMP/robot.png" "$ICONS/AppIcon.icon/Assets/robot.png"
cat >"$ICONS/AppIcon.icon/icon.json" <<'JSON'
{
  "fill" : {
    "solid" : "srgb:1.00000,1.00000,1.00000,1.00000"
  },
  "groups" : [
    {
      "layers" : [
        {
          "image-name" : "robot.png",
          "name" : "robot"
        }
      ],
      "shadow" : {
        "kind" : "none",
        "opacity" : 0
      },
      "specular" : false,
      "translucency" : {
        "enabled" : false,
        "value" : 0
      }
    }
  ],
  "supported-platforms" : {
    "squares" : [
      "macOS"
    ]
  }
}
JSON

mkdir -p "$TMP/car"
xcrun actool "$ICONS/AppIcon.icon" --compile "$TMP/car" --output-format human-readable-text \
  --notices --warnings --output-partial-info-plist "$TMP/car/info.plist" \
  --app-icon AppIcon --include-all-app-icons --enable-on-demand-resources NO \
  --development-region en --target-device mac --minimum-deployment-target 26.0 --platform macosx
cp "$TMP/car/Assets.car" "$ICONS/Assets.car"

(cd "$ROOT/desktop" && npx tauri icon "$TMP/full.png" -o "$TMP/gen" >/dev/null)
for f in 32x32.png 128x128.png 128x128@2x.png icon.icns icon.ico icon.png; do
  cp "$TMP/gen/$f" "$ICONS/$f"
done
echo "icons written to $ICONS"
