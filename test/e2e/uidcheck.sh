#!/bin/sh
# In the town image, a worker (uid agent) cannot read the town's secrets, the runner's
# copies, or the claude token; nor can a watch script (uid watch), and neither reads the
# other's environment. Needs Docker and the image (make image).
set -eu
img=${1:-pw-town:dev}
t=$(mktemp -d)
trap 'rm -rf "$t"' EXIT
mkdir -p "$t/.pw/secrets/claude"
echo "version: 1" > "$t/town.yaml"
echo "sk-test-not-a-token" > "$t/.pw/secrets/claude/token"
chmod 700 "$t/.pw" "$t/.pw/secrets" "$t/.pw/secrets/claude"; chmod 600 "$t/.pw/secrets/claude/token"  # as pw init writes them
docker run --rm -v "$t:/pw-src/town:ro" --entrypoint bash "$img" -c '
bash /usr/local/bin/entry.sh runner --help >/dev/null 2>&1 || true
fail=0
for f in /run/pw/town/.pw/secrets/claude/token /run/pw/town/town.yaml /pw-src/town/.pw/secrets/claude/token; do
  if setpriv --reuid=agent --regid=agent --clear-groups --no-new-privs cat "$f" >/dev/null 2>&1; then
    echo "FAIL: agent read $f"; fail=1
  else
    echo "ok: agent cannot read $f"
  fi
done
# watch scripts run as uid watch, agent steps as uid agent; neither reads the other'"'"'s
# environment (a step holds the Claude token and its task token).
as() { u=$1; shift; setpriv --reuid=$u --regid=$u --clear-groups --no-new-privs --inh-caps=-all --ambient-caps=-all --bounding-set=-all env -i "$@"; }
id -u watch >/dev/null 2>&1 || { echo "FAIL: the image has no uid watch"; exit 1; }
as agent CLAUDE_CODE_OAUTH_TOKEN=sk-test-not-a-token sleep 30 & sleep 1
pid=$(pgrep -u agent -x sleep | head -1)
# control: the same uid does read it, so a pass below is the uid boundary, not a broken check
as agent cat /proc/$pid/environ 2>/dev/null | tr "\0" "\n" | grep -q TOKEN || { echo "FAIL: the environ check itself does not work"; fail=1; }
if as watch cat /proc/$pid/environ 2>/dev/null | tr "\0" "\n" | grep -q TOKEN; then
  echo "FAIL: uid watch read an agent step environ"; fail=1
else
  echo "ok: uid watch cannot read an agent step environ"
fi
{ kill $pid; wait $pid; } 2>/dev/null || true
as watch PW_TOKEN=watch-test-not-a-token sleep 30 & sleep 1
pid=$(pgrep -u watch -x sleep | head -1)
if as agent cat /proc/$pid/environ 2>/dev/null | tr "\0" "\n" | grep -q TOKEN; then
  echo "FAIL: uid agent read a watch run environ"; fail=1
else
  echo "ok: uid agent cannot read a watch run environ"
fi
{ kill $pid; wait $pid; } 2>/dev/null || true
for f in /run/pw/town/.pw/secrets/claude/token /run/pw/town/town.yaml; do
  if as watch cat "$f" >/dev/null 2>&1; then echo "FAIL: watch read $f"; fail=1; else echo "ok: watch cannot read $f"; fi
done
test -d /var/lib/pw/tasks && echo "ok: /var/lib/pw/tasks exists" || { echo "FAIL: no /var/lib/pw/tasks"; fail=1; }
exit $fail'
