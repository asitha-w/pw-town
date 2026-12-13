#!/bin/bash
# PID 1 of every town container, as root. The town's files the service needs are mounted read-only
# under /pw-src/town (/pw-src is root-only, 0700, so uid agent cannot reach the mount even where a bind mount ignores file modes, as on macOS); entry copies them to /run/pw/town owned by uid runner, mode 600, links the
# writable folders mounted under /town-rw, and starts pw as uid runner with only CAP_SETUID and
# CAP_SETGID (to start agent processes, which get neither). The agent uid cannot read the copies.
set -euo pipefail
if [ "${1:-}" = "version" ] || [ ! -f /pw-src/town/town.yaml ]; then exec /usr/local/bin/pw "$@"; fi
# Writable mounts belong to the overseer's uid on Linux: run as that uid so nothing is chowned.
# The owner is read from the mounts themselves: /town-rw is only their parent, made by Docker as root.
for d in /town-rw/*/; do
  [ -d "$d" ] || continue
  owner=$(stat -c %u "$d")
  if [ "$owner" != "0" ] && [ "$owner" != "$(id -u runner)" ]; then usermod -o -u "$owner" runner >/dev/null; break; fi
done
# run folders of steps: the runner writes them, the agent reaches its own by its name only
install -d -m 755 -o runner -g runner /var/lib/pw
install -d -m 711 -o runner -g runner /var/lib/pw/runs
dst=/run/pw/town
install -d -m 700 -o runner -g runner /run/pw "$dst"
cp -a /pw-src/town/. "$dst/"
mkdir -p "$dst/.pw"
for d in state hooks; do
  if [ -d "/town-rw/$d" ]; then rm -rf "$dst/.pw/$d"; ln -s "/town-rw/$d" "$dst/.pw/$d"; fi
done
for d in watches knowledge; do
  if [ -d "/town-rw/$d" ]; then rm -rf "$dst/$d"; ln -s "/town-rw/$d" "$dst/$d"; fi
done
chown -R runner:runner "$dst"
chmod -R go-rwx "$dst"
export PW_TOWN="$dst" PW_IN_CONTAINER=1 HOME=/home/runner
exec setpriv --reuid=runner --regid=runner --init-groups \
  --inh-caps=-all,+setuid,+setgid --ambient-caps=-all,+setuid,+setgid --bounding-set=-all,+setuid,+setgid \
  /usr/local/bin/pw "$@"
