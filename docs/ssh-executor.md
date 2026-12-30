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

   The wrapper is not updated together with approk. When the changelog says
   that it has changed, install the new file on every target; do that while
   no run works there. Old and new wrappers work with old and new versions
   of approk.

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

   approk offers the server only the host key types that `known_hosts` has
   for this host (as OpenSSH does), so a file with the `ssh-ed25519` line
   alone works with a server that has more host keys. `known_hosts` is read
   **at start only**: after you change it, restart approk. On a failed host
   key check the error says what is wrong: `no host key for <host:port> in
   known_hosts` (add it with `ssh-keyscan`), or `host key mismatch for ...`
   (the server presented a key, named by type and SHA256 fingerprint, that
   is not in the file: if the host key really changed, replace the entry
   and restart approk; otherwise this may be an attack). A host with a
   `@cert-authority` line keeps the default list of types.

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
- A cancel or timeout that comes while a part is still starting stops it too:
  the script then does not start, and the part ends with status 254 and
  `killed before the start` in its log. The kill leaves a mark for this in
  the work directory, which is removed with its answer, so the next attempt
  of a test or a later revert starts normally.
- A kill that finds nothing to stop waits up to 3 seconds for the start and
  then answers `nothing to kill` with status 254, not with success. Usually
  the script had just ended by itself, and approk has its exit status. What
  remains: a start that reaches the target more than 3 seconds after the kill
  (a very slow or overloaded host) still runs the script. approk then waits
  for its end and otherwise reports `the remote process did not stop`.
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

## Actions for the approk container through ssh (`host-root`)

The [example actions](deployment.md#example-actions) that act on the approk container itself (`approk-doctor`, `validate-config`, `backup-database`, `restart-approk` and `approk-logs`) need a docker executor and a Docker socket proxy that allows `POST` and `EXEC`. If you would rather not run such a proxy, the same five actions work through an `ssh` executor on the Docker host, with `docker exec`, `docker logs` and `docker restart` in the code of the parts. A sixth, `check-disk-space`, reads the file systems of the host itself instead of the volumes of the container:

- the actions are in [`examples/templates/ssh-host-root`](../examples/templates/ssh-host-root), with the same ids, the same rate limits and the group `setup` as the examples of the same name;
- the configuration is [`examples/config.container-ssh.yaml`](../examples/config.container-ssh.yaml): the container configuration plus an `ssh` executor named `host-root`, and `allow_adhoc: false` for the executor `local`. The values of `host-root` (`host`, `user`, `key_file`, `known_hosts`, `wrapper`) are placeholders: replace `host` by the address under which the container reaches the Docker host and adapt the rest. The file is tested only by loading it with `approk validate` (with a generated test key); it has not been checked against a real host, a real `sshd` or a real Docker daemon, and neither have the actions. The executors of `config.container-docker.yaml` and `config.container-ssh.yaml` can stand side by side; then the actions of both kinds load, but the file names and ids are the same, so install one variant of each action only.

**approk never installs them.** An example in `examples/actions` is written into an empty actions directory at the first start (see [Example actions](deployment.md#example-actions)); these variants run as root on the host and are templates on purpose. They are not built into the binary, and `actions.install_examples` has nothing to do with them. Copy the ones you want into your actions directory yourself, after you have read what they run and set up the executor:

```sh
cp examples/templates/ssh-host-root/*.yaml <APPDATA>/actions/
docker exec approk approk validate      # every file must say ok
```

`cp` replaces a file of the same name without asking: if your actions directory already holds `check-disk-space.yaml` (the example for the executor `local`, installed at the first start), the copy overwrites it with the host variant. Look at `ls <APPDATA>/actions` first, or use `cp -n` to keep what is there.

The variants have the ids of the examples that approk installs. Two files with the same id do not work side by side: approk keeps the first file by path and reports the other as `duplicate action id`. If an earlier start installed the docker examples, delete those files first (and keep only one variant of each action).

This applies to a new installation too: with `config.container-ssh.yaml` the docker examples are skipped (the executor `docker` is missing), and approk installs `check-disk-space` and `check-sandbox` (the versions for the executor `local`) into an empty directory but none of the variants, so the actions directory holds no `host-root` action until you copy them. `check-disk-space` exists in both forms with one id.

**One variant per id.** If you want both forms of `check-disk-space` (the host and the volumes of the container), rename one of them: change its `id:` and its file name, for example to `check-disk-space-container` for the example on the executor `local`. Example: the ssh variant stays `check-disk-space` and reads the host, the `local` example runs as `check-disk-space-container`, and the five other actions are the host variants of this directory (the docker examples are not installed). A client that may run an action by its id needs the new id in its `--actions` too.

### What `host-root` means

- **Root on the host.** The executor logs in as `root` on the Docker host, and everything a part runs there runs as root. A user who can run `docker` can start a container that mounts the whole file system of the host, so a non-root user in the `docker` group is not much less. Approved code on this executor can read and change everything on the host, including the files of every other container. The sandbox of the `script` executor (Landlock, the separate script user, `sandbox.*`) does not apply here: it confines scripts that run inside the approk container, and nothing of it reaches a part that runs on an `ssh` target (SPEC 10.4, "Not covered"). The wrapper on the host and the approval are the only layers.
- **The forced command limits the key, not the code.** The line in `authorized_keys` pins the key to the wrapper and forbids a shell, a terminal and forwarding. The wrapper runs the script that approk sends it, so the key is as good as root and its file is the secret to protect: read-only mount, mode `0400` or `0600`, owned by the user approk runs as. Scripts of a `script` executor must not be able to read it (Landlock or a separate script user keeps them away; `approk doctor` warns when they could).
- **Fixed actions with an approval only.** `allow_adhoc: false` keeps ad-hoc scripts off the executor, and every action sets `approval: required`, so a person approves each run after reading its code. These variants only read, write one new file, or restart one container, and name what they touch (`container:approk`, or the paths for `check-disk-space`) as target. Be as strict with what else you put on this executor, and with clients that may submit actions (`--submit-action`): each such action is root code once it is approved.
- **Why the group `setup`.** A client is allowed whole groups (`approk client add <name> --actions group:setup`). The actions maintain approk and its host, so they sit in the group `setup`, like the examples that act through docker, and not in a group of everyday work such as `maintenance`. Give `group:setup` only to a client that may ask for maintenance of approk; a pattern such as `*` or `restart-*` can match more than you mean. With `review.required_for: ["group:setup"]` a second client reads every run of the group before it is approved.

### Set up the host

1. Allow key-only root logins for approk: `PermitRootLogin prohibit-password` in the `sshd` configuration of the host (some hosts ship another setting). Use a key that is only for approk.
2. Install the wrapper as in [Target host setup](#target-host-setup) and make its base directory private to root: `install -d -m 700 /var/lib/approk`.
3. Put the public key into `/root/.ssh/authorized_keys` with the forced command, with `root` as the user:

   ```
   command="APPROK_WRAPPER_BASE=/var/lib/approk /usr/local/bin/approk-wrapper",no-pty,no-port-forwarding,no-agent-forwarding,no-X11-forwarding ssh-ed25519 AAAA... approk
   ```

4. Record the host key (`ssh-keyscan -p 22 <HOST> > <APPDATA>/keys/known_hosts`) and mount `keys` read-only into the container. `approk validate` and the start fail when the key or the `known_hosts` file is missing or cannot be read by the user approk runs as.
5. The host needs the `docker` command and GNU `date` (`date -d`, used by the test of `restart-approk`). The container must be named `approk`; change the name in the actions if it is not.

Four of the actions use `docker exec approk ...`, so the container must be running when a run starts.

### The actions

| Action | Category | What it does |
|---|---|---|
| `approk-doctor` | safe | `docker exec approk approk doctor` |
| `validate-config` | safe | `docker exec approk approk validate`: the configuration and every action file |
| `approk-logs` | safe | `docker logs --tail 200 approk`; the output is shown to everyone who can read run logs |
| `backup-database` | safe | `approk backup /data/backup/approk-<date>.db` in the container, then lists the newest copies |
| `restart-approk` | safe, then irreversible | `approk validate`, then `docker restart approk` and a test that waits for a healthy instance |
| `check-disk-space` | safe | `df -h` and `df -i` of `/`, `/boot`, `/mnt/cache`, `/mnt/user`, every `/mnt/disk<N>` and every other pool mounted below `/mnt`; fails below `min_free_percent` (default 10). The paths are those of an Unraid host (missing ones are named, not an error): adapt them for another host. It reads only. |

- **Backups are not rotated.** `backup-database` writes a new file in every run into the data volume, next to the database, and approk never deletes one. The action allows 6 runs per hour (`rate_limit`), which can be 144 files a day. The copy holds the database only, not the secret key, the archive, the actions or the configuration: copy the files off the host and delete old ones (see [Backup](deployment.md#backup)); rotating them is up to you, for example with a job on the host that deletes the files in the data volume's `backup` directory after they were copied away.
- **`restart-approk` restarts approk itself.** Its second part has `restarts_approk: true` and the category `irreversible`. The approver sees "Restarts approk itself" and, because of the category, has to confirm a second time that a restart cannot be undone. `restarts_approk` is part of the approval binding: changing it later needs a new approval. The script runs detached on the host through the wrapper and survives the shutdown of approk. After the restart approk resumes the run and runs the `test` of the part: the instance has to be healthy and must have started less than 3 minutes ago, so the old instance cannot pass it. Nothing the restart command prints after the shutdown is collected, and the test is the only thing that decides success (see [A part that restarts approk](actions.md#a-part-that-restarts-approk)). The test gives the new instance `retries: 12` times 5 seconds, and the run waits for approk at most `limits.restart_wait` (5 minutes by default).

## When the target stops answering

`connect_timeout` bounds the TCP connect and the SSH handshake. After that,
every request to the wrapper has a deadline, and approk closes the
connection when it passes, also when the target hangs or the network path
drops packets: file transfers and output reads end with the run (cancel or
`limits.run_timeout_max`), a status check with the page or API request
that asked for it, and the cleanup of a work directory after a minute. A
kill request gets the kill grace plus 5 seconds. Outputs are cut off at
`limits.max_value_bytes` while they are read.
