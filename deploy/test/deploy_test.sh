#!/bin/sh
# Holds the walls of compose.yml and seccomp.json. Needs docker compose and jq; starts no container.
set -eu
cd "$(dirname "$0")/.."

# env -i, so that a setting in the caller's shell does not stand in for one of the example's.
config=$(env -i PATH="$PATH" HOME="$HOME" docker compose -f compose.yml --env-file test/example.env config --format json)

failed=$(printf '%s\n' "$config" | jq -r '
  def must(ok; what): if ok then empty else what end;
  def mounts: [.volumes[]? | "\(.type):\(.source):\(.target)\(if .read_only then ":ro" else "" end)"];

  ["no-new-privileges:true"] as $plain
  | ($plain + ["seccomp=./seccomp.json"]) as $sandboxed
  | {
      gate: {command: "gate", networks: ["door", "out", "wheel"], security: $plain,
        memory: 402653184, pids: 128, tmpfs: ["/tmp"], mounts: ["volume:data:/data"], health: "gate"},
      browser: {command: "hand", networks: ["out", "wheel"], security: $sandboxed,
        memory: 2147483648, pids: 4096, tmpfs: ["/tmp", "/run:mode=1777"],
        mounts: ["volume:profile:/profile", "volume:chrome:/chrome:ro"], health: "hand"},
      egress: {command: "egress", networks: ["internet", "out"], security: $plain,
        memory: 268435456, pids: 128, tmpfs: ["/tmp"], mounts: [], health: "egress"},
      updater: {command: "update", networks: ["out"], security: $sandboxed,
        memory: 1073741824, pids: 512, tmpfs: ["/tmp", "/etc/opt/chrome/policies"],
        mounts: ["volume:chrome:/chrome"], health: "update"}
    } as $want
  # Any other key, such as privileged, cap_add, devices or network_mode, is a hole until shown otherwise.
  | ["cap_drop", "command", "cpus", "depends_on", "entrypoint", "environment", "healthcheck", "hostname",
     "image", "init", "logging", "mem_limit", "networks", "pids_limit", "ports", "read_only", "restart",
     "security_opt", "shm_size", "stop_grace_period", "tmpfs", "ulimits", "user", "volumes"] as $allowed
  | . as $c
  | must((.services | keys) == ($want | keys); "the services are not gate, browser, egress and updater"),
    (.services | to_entries[] | .key as $name | .value as $s | $want[$name] // empty | . as $w
      | ($s | keys - $allowed | .[] | "\($name): \(.) is set"),
        ($s |
          must(.command == [$w.command] and .entrypoint == null; "\($name): does not run \($w.command)"),
          must(.user == "10001:10001"; "\($name): not user 10001"),
          must(.read_only == true; "\($name): root filesystem is writable"),
          must(.cap_drop == ["ALL"]; "\($name): capabilities are not all dropped"),
          must(.security_opt == $w.security; "\($name): security_opt is not \($w.security)"),
          must((.networks | keys) == $w.networks; "\($name): networks are not \($w.networks)"),
          must((.mem_limit // 0 | tonumber) == $w.memory; "\($name): memory limit"),
          must(.pids_limit == $w.pids; "\($name): process limit"),
          must(.tmpfs == $w.tmpfs; "\($name): tmpfs is not \($w.tmpfs)"),
          must(mounts == $w.mounts; "\($name): volumes are not \($w.mounts)"),
          must(.healthcheck.test == ["CMD", "/usr/local/bin/browser-mcp", "health", $w.health]
            and .healthcheck.disable != true; "\($name): healthcheck"),
          must(.healthcheck.retries == 2; "\($name): unhealthy after another number of checks than 2"),
          must(.init == true; "\($name): no init"),
          must(.logging == {driver: "local", options: {"max-size": "10m", "max-file": "3"}}; "\($name): logs are not bounded"),
          must(.restart == "unless-stopped"; "\($name): restart policy"),
          must(.ulimits == (if $name == "browser" then {core: 1} else null end); "\($name): ulimits"),
          must(.stop_grace_period == "20s"; "\($name): not 20 s to stop"),
          must($name == "gate" or .ports == null; "\($name): publishes a port"))),
    (.services.browser |
      must(.hostname == "browser"; "browser: hostname"),
      must(.cpus == 2; "browser: cores limit"),
      must((.shm_size // 0 | tonumber) == 536870912; "browser: shared memory")),
    must([.services.gate.ports[]? | .host_ip] == ["127.0.0.1"];
      "gate: not published once, on the loopback of the host alone"),
    must(.services.gate.environment | .HTTPS_PROXY == "http://egress:3128" and .NO_PROXY == "browser";
      "gate: does not go out through egress"),
    must(.services.updater.environment.HTTPS_PROXY == "http://egress:3128";
      "updater: does not go out through egress"),
    must((.networks | keys) == ["door", "internet", "out", "wheel"]; "the networks are not the four"),
    (("wheel", "out") as $n | $c.networks[$n] // {} |
      must(.internal == true and .driver_opts == {"com.docker.network.bridge.gateway_mode_ipv4": "isolated"}
        and (keys - ["driver_opts", "internal", "ipam", "name"]) == []; "network \($n): not sealed")),
    (("door", "internet") as $n | $c.networks[$n] // {} |
      must((keys - ["ipam", "name"]) == []; "network \($n): not an ordinary one of this stack")),
    # A named volume with driver options can be any folder of the host, or the Docker socket.
    (.volumes | to_entries[] | must((.value | keys) == ["name"]; "volume \(.key): not a plain volume"))
')

# The host's port is a setting, and no value of it may open the gate beyond loopback.
published() {
    env -i PATH="$PATH" HOME="$HOME" BROWSER_MCP_PORT="$1" docker compose -f compose.yml \
        --env-file test/example.env config --format json 2>/dev/null |
        jq -r '.services.gate.ports[] | "\(.host_ip):\(.published):\(.target)"'
}
[ "$(published '')" = 127.0.0.1:8080:8080 ] ||
    failed="$failed
gate: not published on port 8080 by default"
[ "$(published 9000)" = 127.0.0.1:9000:8080 ] ||
    failed="$failed
gate: BROWSER_MCP_PORT does not move the port on loopback"
# Compose refusing the value prints nothing, which is as good.
! published 0.0.0.0:80 | grep -qv '^127\.0\.0\.1:' ||
    failed="$failed
gate: BROWSER_MCP_PORT=0.0.0.0:80 opens it beyond loopback"

# The default profile of Docker Engine 29.9.2 (github.com/moby/profiles, seccomp v0.2.4), as the
# checksum of `jq -S -c . default.json` once its seven rules for socket alone and the name socketcall,
# which opens any socket for a 32-bit program, are out: no copy to keep, and no network to fetch one.
default=a80f16932335b44558907de243cb42a252cefe20a1cdf9521ca5d36aa881946f
# The three calls Chrome's sandbox needs, the first two only to make new namespaces. Then the only
# sockets there are: unix ones, and stream and datagram ones of IPv4 and IPv6.
added='[{"names":["clone"],"action":"SCMP_ACT_ALLOW","args":[{"index":0,"value":235012096,"valueTwo":0,"op":"SCMP_CMP_MASKED_EQ"}]},
  {"names":["unshare"],"action":"SCMP_ACT_ALLOW","args":[{"index":0,"value":4026531839,"valueTwo":0,"op":"SCMP_CMP_MASKED_EQ"}]},
  {"names":["chroot"],"action":"SCMP_ACT_ALLOW"}]'
added=$(jq -n --argjson calls "$added" '$calls + [[1, 1], [1, 2], [1, 5], [2, 1], [2, 2], [10, 1], [10, 2] |
  {names: ["socket"], action: "SCMP_ACT_ALLOW", args: [{index: 0, value: .[0], op: "SCMP_CMP_EQ"},
    {index: 1, value: 15, valueTwo: .[1], op: "SCMP_CMP_MASKED_EQ"}]}]')

jq -e --argjson added "$added" '.syscalls[-10:] == $added' seccomp.json >/dev/null ||
    failed="$failed
seccomp.json: the last ten entries are not the ones Chrome's sandbox needs and the sockets it may open"
rest=$(jq -S -c 'del(.syscalls[-10:])' seccomp.json | shasum -a 256)
[ "${rest%% *}" = "$default" ] ||
    failed="$failed
seccomp.json: differs from Docker's default by more than those entries"

if [ -n "$failed" ]; then
    printf '%s\n' "$failed" | sed '/^$/d; s/^/FAIL: /' >&2
    exit 1
fi
echo "deploy: all checks passed"
