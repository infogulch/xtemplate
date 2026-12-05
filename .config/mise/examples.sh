#!/usr/bin/env bash
# Bash (not nu) so SIGINT traps cleanly kill all spawned servers (nushell #13394/#18090).
set -o pipefail

base="${1:-9000}"
root="${MISE_PROJECT_ROOT:-$(git rev-parse --show-toplevel)}"
dist="$root/dist"
logs="$dist/_runs/examples-logs"
mkdir -p "$logs"

apps=(hub contacts sse-chat blog filebrowser embedded dotprovider datastar authz)
pids=()
echo "xtemplate examples are starting:"
for i in "${!apps[@]}"; do
    name="${apps[$i]}" port=$((base + i)) bin="$dist/xtemplate" args=(--config-file config.json)
    [[ $name == embedded ]] && bin="$dist/example-embedded" args=()
    [[ $name == dotprovider ]] && bin="$dist/example-dotprovider"
    (cd "$root/examples/$name" && exec "$bin" "${args[@]}" --listen "127.0.0.1:$port") >"$logs/$name.log" 2>&1 &
    pids+=($!)
    printf '  http://localhost:%d  %s\n' "$port" "$name"
done

trap 'kill "${pids[@]}" 2>/dev/null; wait 2>/dev/null; exit 0' INT TERM
printf '\nBrowse them all at  ->  http://localhost:%d\nLogs: %s\nPress Ctrl+C to stop all servers.\n' "$base" "$logs"
wait
