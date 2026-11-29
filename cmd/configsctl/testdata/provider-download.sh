#!/usr/bin/env bash
set -euo pipefail

if [[ "$1" != release || "$2" != download ]]; then
  exit 1
fi
shift 3

ASSET=""
DESTINATION=""
while [[ "$#" -gt 0 ]]; do
  case "$1" in
    --repo)
      shift 2
      ;;
    --pattern)
      ASSET="$2"
      shift 2
      ;;
    --dir)
      DESTINATION="$2"
      shift 2
      ;;
    *)
      exit 1
      ;;
  esac
done

if [[ "$ASSET" != "$CONFIGS_TEST_EXPECTED_ASSET" ]]; then
  exit 1
fi
if [[ -z "$DESTINATION" ]]; then
  exit 1
fi
cp "$CONFIGS_TEST_SOURCE_ARCHIVE" "$DESTINATION/$ASSET"
