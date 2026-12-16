#!/usr/bin/env bash
# tweet-reset-password.sh — reset a user's password to 654321.
#
# Run it on the account's root node. The password is kept in two places and
# both are reset:
#   1. the Tweet account object holds the password's content id, which login
#      compares for an account not yet bound to Leither (no authUid); the
#      reset_password entry rewrites it for such an account only.
#   2. Leither holds the guest sign-in that a bound account (authUid) uses;
#      SetUserInfo, run with the node's identity, sets its new password.
# An owner account signs in with its key and has no password in Leither, so
# step 2 is skipped for it.
#
#   tweet-reset-password.sh [-w LEITHER_DIR] [-a APP_ID] [-k AUTHOR_KEY] USERNAME
#
# APP_ID defaults to the release app (tweet1); pass the debug app's id for twbe.
# AUTHOR_KEY defaults to the only *.key file beside Leither.
set -euo pipefail

usage() { sed -n '2,17p' "$0" | sed 's/^# \{0,1\}//'; exit "${1:-0}"; }

PASSWORD="654321"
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
command -v curl >/dev/null || { echo "curl is required." >&2; exit 1; }

if [[ -z "$AUTHOR_KEY" ]]; then
  keys=("$LEITHER_DIR"/*.key)
  if [[ ${#keys[@]} -ne 1 || ! -f "${keys[0]}" ]]; then
    echo "Pass the app author's key with -k." >&2; exit 1
  fi
  AUTHOR_KEY="${keys[0]}"
fi

# Leither runs commands relative to its own directory.
cd "$LEITHER_DIR"

# 1. The Tweet account. The entry acts only while this request file exists, so
#    it is removed as soon as the call returns, whatever the outcome.
REQUEST="$LEITHER_DIR/tweet.password-reset.json"
trap 'rm -f -- "$REQUEST" "$REQUEST.tmp"' EXIT
( umask 077
  TWEET_USERNAME="$username" TWEET_PASSWORD="$PASSWORD" python3 -c '
import json, os
print(json.dumps({"username": os.environ["TWEET_USERNAME"], "password": os.environ["TWEET_PASSWORD"]}))
' > "$REQUEST.tmp" )
mv -f "$REQUEST.tmp" "$REQUEST"

reply=$("$LEITHER_BIN" lpki runapp --id "$APP_ID" reset_password --app-ver last \
          -r "username=$username" -a "$AUTHOR_KEY" --json -Q 2>&1 | tail -n 1) || true
rm -f -- "$REQUEST"

ids=$(TWEET_REPLY="$reply" python3 - <<'PY'
import json, os, sys
try:
    envelope = json.loads(os.environ["TWEET_REPLY"])
    result = json.loads((envelope.get("data") or {}).get("result") or "null")
except ValueError:
    result = None
if not isinstance(result, dict) or result.get("success") is not True:
    message = result.get("message") if isinstance(result, dict) else os.environ["TWEET_REPLY"]
    print(f"Resetting the account's password failed: {message}", file=sys.stderr)
    sys.exit(1)
print(result.get("userid") or "", result.get("authUid") or "")
PY
)
read -r account_id auth_uid <<<"$ids" || true
echo "Account '$username': stored password reset to $PASSWORD, if the account is not bound to Leither yet."

# 2. Leither's sign-in for the account.
if [[ -z "$auth_uid" ]]; then
  echo "The account is not bound to a Leither identity; nothing more to reset."
  exit 0
fi
if [[ ! "$auth_uid" =~ ^[A-Za-z0-9_-]{27}$ ]]; then
  echo "The account names an invalid Leither identity '$auth_uid'." >&2; exit 1
fi
if [[ -f tweet.node.json ]] && TWEET_UID="$auth_uid" python3 -c '
import json, os, sys
sys.exit(0 if os.environ["TWEET_UID"] in json.load(open("tweet.node.json")).get("owners", {}) else 1)'; then
  echo "'$username' is an owner of this node and signs in with its key; Leither keeps no password for it."
  exit 0
fi

"$LEITHER_BIN" lpki runscript -s "local auth=require('auth'); return auth.SetUserInfo(request.sid, {userid='$auth_uid', newpass='$PASSWORD'})" >/dev/null 2>&1 || true

# SetUserInfo's reply does not say whether the password changed, so sign in
# with it on this node and compare the identity that answers. Leither knows the
# account by its id when its username was already taken on this node.
port=$(python3 -c 'import json; print(json.load(open("SystemVars.json"))["ServicePort"])')
for name in "$account_id" "$username"; do
  body="Cs5\"Login\"a2{s${#name}\"$name\"s${#PASSWORD}\"$PASSWORD\"}z"
  login=$(curl -sS --max-time 20 -H 'Content-Type: application/hprose' --data-binary "$body" \
            "http://127.0.0.1:$port/webapi/" || true)
  if [[ "$login" == R* && "$login" == *"\"$auth_uid\""* ]]; then
    echo "Leither sign-in for '$username' ($auth_uid): password reset to $PASSWORD."
    exit 0
  fi
done
echo "Leither did not apply the new password for '$username' ($auth_uid); sign-in replied: ${login:-nothing}" >&2
echo "This is a Leither bug: SetUserInfo stops at its own 'userid' key in random map order" >&2
echo "(Leither/cfa532-docs/reference/RUNTIME_ISSUES.md, P20). Running the script again is safe." >&2
exit 1
