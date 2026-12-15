# ssh executor

The `ssh` executor runs parts on a remote host through a small wrapper
script. approk never opens an interactive shell: the key it uses is pinned to
the wrapper with a forced command, and the host key is checked against a
`known_hosts` file (required).

## Target host setup

1. Create an unprivileged user for approk and a base directory for run work
   directories:

   ```sh
   useradd --system --create-home approk
   install -d -m 700 -o approk -g approk /var/lib/approk
   ```

2. Install the reference wrapper from
   [`contrib/approk-wrapper.sh`](../contrib/approk-wrapper.sh) (also shipped
   in the image at `/usr/local/share/approk/approk-wrapper.sh`):

   ```sh
   install -m 755 approk-wrapper.sh /usr/local/bin/approk-wrapper
   ```

   It needs `bash`, `setsid`, `timeout`, `tail` and `base64` (coreutils and
   util-linux).

3. Add approk's public key to `~approk/.ssh/authorized_keys` with a forced
   command and no forwarding:

   ```
   command="APPROK_WRAPPER_BASE=/var/lib/approk /usr/local/bin/approk-wrapper",no-pty,no-port-forwarding,no-agent-forwarding,no-X11-forwarding ssh-ed25519 AAAA... approk
   ```

   Grant extra rights (for example specific `sudo` commands) only as needed
   by your actions.

4. On the approk side, record the host key:

   ```sh
   ssh-keyscan -p <PORT> <HOST> > <APPDATA>/keys/known_hosts
   ```

## Configuration

```yaml
executors:
  host-ssh:
    type: ssh
    allow_adhoc: true
    host: "<HOST>"
    port: 22
    user: "approk"
    key_file: "/keys/id_ed25519"
    known_hosts: "/keys/known_hosts"
    wrapper: "/usr/local/bin/approk-wrapper"   # command approk requests; a forced command takes precedence
    connect_timeout: 10s
```

## What the wrapper does

- Each part runs as its own process group under `setsid` with a hard
  `timeout`; cancel sends `TERM`, then `KILL` after the grace period.
- Each run gets its own work directory (`$APPROK_WORKDIR`) below the base
  directory. Parts exchange values through files there.
- PID files let approk report whether processes of an interrupted run are
  still alive (run page, "Check targets").
- Optional limits: `APPROK_WRAPPER_MAX_SECONDS`, `APPROK_WRAPPER_MAX_BYTES`,
  `APPROK_WRAPPER_MAX_GET`, `APPROK_WRAPPER_KILL_GRACE`.

## Restarting approk from a part

A part with `restarts_approk: true` (see
[actions](actions.md#a-part-that-restarts-approk)) keeps running on the
target when approk shuts down: the wrapper runs it detached, and approk does
not kill it. After the restart approk reconnects, waits until the script
has ended on the target (within `limits.restart_wait`; the wrapper's status
says whether it still runs) and then runs the test of the part. The output the script writes after the shutdown is not collected.

## When the target stops answering

`connect_timeout` bounds the TCP connect and the SSH handshake. After that,
every request to the wrapper has a deadline, and approk closes the
connection when it passes, also when the target hangs or the network path
drops packets: file transfers and output reads end with the run (cancel or
`limits.run_timeout_max`), a status check with the page or API request
that asked for it, and the cleanup of a work directory after a minute. A
kill request gets the kill grace plus 5 seconds. Outputs are cut off at
`limits.max_value_bytes` while they are read.
