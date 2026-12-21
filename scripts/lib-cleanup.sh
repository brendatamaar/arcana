#!/usr/bin/env bash
# Removes what ONE Arcana installation left in Docker, and nothing else (sourced, not run).
#
# Every resource of Arcana has the label arcana.managed=true, also those of a real Arcana on the same host.
# Only arcana.instance=<installation ID> tells them apart, so nothing here removes by arcana.managed.
# scripts/cleanupcheck (part of make check) enforces that for every script and workflow.

# list_resources FILTER prints one line per container, network and volume: kind, name, installation ID.
list_resources() {
  docker ps -a --filter "$1" --format 'container {{.Names}} {{.Label "arcana.instance"}}' &&
    docker network ls --filter "$1" --format 'network {{.Name}} {{.Label "arcana.instance"}}' &&
    docker volume ls --filter "$1" --format 'volume {{.Name}} {{.Label "arcana.instance"}}'
}

# list_all_managed prints the resources of every installation on this host. Never remove from this list.
list_all_managed() { list_resources label=arcana.managed=true; } # cleanup-check: list only

# show_resources indents a list for people.
show_resources() { sed -E 's/^([a-z]+) ([^ ]+) ?(.*)$/  \1 \2 (installation \3)/' <<<"$1" >&2; }

# warn_other_installations names the managed resources that exist before a script creates its own.
warn_other_installations() {
  local others
  others="$(list_all_managed)" || return 1
  [ -n "$others" ] || return 0
  echo "WARNING: this host has resources of another Arcana installation. This script does not touch them:" >&2
  show_resources "$others"
}

# installation_id DATA_DIR prints the installation ID in the database of a data_dir, or fails.
installation_id() {
  [ -f "$1/arcana.db" ] || return 1
  python3 - "$1/arcana.db" <<'PY'
import pathlib, re, sqlite3, sys
try:
    db = sqlite3.connect(pathlib.Path(sys.argv[1]).resolve().as_uri() + "?mode=rw", uri=True, timeout=10)
    found = db.execute("SELECT value FROM meta WHERE key = 'install_id'").fetchone()
except sqlite3.Error as error:
    sys.exit(f"cleanup: reading {sys.argv[1]}: {error}")
if not found or not re.fullmatch(r"sbx_[a-z2-7]{20}", found[0]):
    sys.exit(f"cleanup: {sys.argv[1]} has no valid installation ID")
print(found[0])
PY
}

# remove_installation ID removes the resources of one installation, then lists them again and reports what
# that list shows. It fails if something is still there. Stop the installation's server first.
remove_installation() {
  local id="$1" own kind name left
  # An empty ID would filter for resources with an empty label.
  [[ "$id" =~ ^sbx_[a-z2-7]{20}$ ]] || { echo "cleanup: '$id' is not an installation ID; nothing was removed" >&2; return 1; }
  own="$(list_resources "label=arcana.instance=$id")" || { echo "cleanup: Docker could not be listed; nothing was removed" >&2; return 1; }
  while read -r kind name _; do
    # A failure is not forced: Docker prints the reason and the list below shows what is left.
    case "$kind" in
      container) docker rm -f "$name" >/dev/null || true ;;
      network) docker network rm "$name" >/dev/null || true ;;
      volume) docker volume rm "$name" >/dev/null || true ;;
    esac
  done <<<"$own"
  left="$(list_resources "label=arcana.instance=$id")" || { echo "cleanup: Docker could not be listed again; the result is unknown" >&2; return 1; }
  if [ -n "$left" ]; then
    echo "cleanup: not removed:" >&2
    show_resources "$left"
    return 1
  fi
  echo "cleanup: Docker lists nothing of installation $id any more" >&2
}

# cleanup_installation DATA_DIR removes what the installation with this data_dir left in Docker. If its ID
# cannot be read it removes nothing and prints every managed resource, because it cannot tell which are its own.
cleanup_installation() {
  local id left
  if id="$(installation_id "$1")"; then
    remove_installation "$id"
    return $? # a bare return in an exit trap gives the status from before the trap
  fi
  echo "cleanup: no installation ID in $1; nothing was removed from Docker" >&2
  left="$(list_all_managed)" || { echo "cleanup: Docker could not be listed" >&2; return 1; }
  if [ -z "$left" ]; then
    echo "cleanup: Docker lists no managed resources" >&2
    return 0
  fi
  echo "cleanup: managed resources on this host, of this run or of another installation:" >&2
  show_resources "$left"
  return 1
}
