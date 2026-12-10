#!/usr/bin/env bash
# Keep the HBuilderX root entry files in sync with src/ (the source of truth).
# HBuilderX imports this directory and reads main.js/App.vue/pages.json/pages/
# from the root, while the repo keeps sources under src/.
set -euo pipefail
cd "$(dirname "$0")"
cp src/App.vue ./App.vue
cp src/pages.json ./pages.json
mkdir -p pages/index
cp src/pages/index/index.vue ./pages/index/index.vue
echo "synced HBuilderX root files from src/"
