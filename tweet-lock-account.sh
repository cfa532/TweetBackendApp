#!/usr/bin/env bash
# tweet-lock-account.sh — lock a user's account and ban its device.
#
# Run it on admin's root node. The account can no longer sign in or write, and
# the device it registered from can no longer register a new account on any
# node, once the ban list has reached that node.
#
#   tweet-lock-account.sh [-w LEITHER_DIR] [-a APP_ID] [-k AUTHOR_KEY] USERNAME
#
# APP_ID defaults to the release app (tweet1); pass the debug app's id for twbe.
# AUTHOR_KEY defaults to the only *.key file beside Leither.
set -euo pipefail

usage() { sed -n '2,11p' "$0" | sed 's/^# \{0,1\}//'; exit "${1:-0}"; }

APP_ID="heWgeGkeBX2gaENbIBS_Iy1mdTS"
LEITHER_DIR="${TWEET_LEITHER_DIR:-}"
AUTHOR_KEY=""; username=""
while (( $# )); do
  case "$1" in
    -w) LEITHER_DIR="${2:-}"; shift 2 ;;
    -a) APP_ID="${2:-}"; shift 2 ;;
    -k) AUTHOR_KEY="${2:-}"; shift 2 ;;
    -h|--help) usage 0 ;;
    -*) echo "Unknown option $1" >&2; usage 1 ;;
    *) username="$1"; shift ;;
  esac
done

# The same rule the node applies to a username.
if [[ ! "$username" =~ ^[A-Za-z0-9_-]{1,20}$ ]]; then
  echo "Give a username of 1-20 letters, digits, '_' or '-'." >&2
  usage 1
fi

if [[ -z "$LEITHER_DIR" ]]; then
  if [[ -x ./Leither ]]; then LEITHER_DIR=$(pwd)
  elif [[ -x "$(dirname "$0")/Leither" ]]; then LEITHER_DIR=$(cd "$(dirname "$0")" && pwd)
  else echo "Leither was not found here. Pass its directory with -w." >&2; exit 1; fi
fi
LEITHER_DIR=$(cd "$LEITHER_DIR" && pwd)
LEITHER_BIN="$LEITHER_DIR/Leither"
[[ -x "$LEITHER_BIN" ]] || { echo "No Leither executable in $LEITHER_DIR." >&2; exit 1; }
command -v python3 >/dev/null || { echo "python3 is required." >&2; exit 1; }

if [[ -z "$AUTHOR_KEY" ]]; then
  keys=("$LEITHER_DIR"/*.key)
  if [[ ${#keys[@]} -ne 1 || ! -f "${keys[0]}" ]]; then
    echo "Pass the app author's key with -k." >&2; exit 1
  fi
  AUTHOR_KEY="${keys[0]}"
fi

# Leither runs commands relative to its own directory.
cd "$LEITHER_DIR"

# The entry acts only while this request file exists, so it is removed as soon
# as the call returns, whatever the outcome.
REQUEST="$LEITHER_DIR/tweet.account-lock.json"
trap 'rm -f -- "$REQUEST" "$REQUEST.tmp"' EXIT
( umask 077
  TWEET_USERNAME="$username" python3 -c '
import json, os
print(json.dumps({"username": os.environ["TWEET_USERNAME"]}))
' > "$REQUEST.tmp" )
mv -f "$REQUEST.tmp" "$REQUEST"

reply=$("$LEITHER_BIN" lpki runapp --id "$APP_ID" lock_account --app-ver last \
          -r "username=$username" -a "$AUTHOR_KEY" --json -Q 2>&1 | tail -n 1) || true
rm -f -- "$REQUEST"

TWEET_REPLY="$reply" TWEET_USERNAME="$username" python3 - <<'PY'
import json, os, sys
name = os.environ["TWEET_USERNAME"]
try:
    envelope = json.loads(os.environ["TWEET_REPLY"])
    result = json.loads((envelope.get("data") or {}).get("result") or "null")
except ValueError:
    result = None
if not isinstance(result, dict) or result.get("success") is not True:
    message = result.get("message") if isinstance(result, dict) else os.environ["TWEET_REPLY"]
    print(f"Locking '{name}' failed: {message}", file=sys.stderr)
    sys.exit(1)
print(f"Account '{name}' ({result.get('userid')}) is locked.")
if result.get("deviceBanned"):
    print("Its device is banned from registering again.")
else:
    print(f"Its device is not banned: {result.get('message')}")
    sys.exit(2)
PY
