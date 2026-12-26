# Remote builders over SSH

## Summary

A developer on an x86_64 workstation builds an arm64 project today by running
every arm64 build container under QEMU user-mode. That works, but emulation is
several times slower than native execution. When a native arm64 machine is on
the same network, yoe should send the arm64 unit builds to it and keep
everything else local.

This spec describes v1: the workstation (the **client**) keeps the build graph
and the scheduler, and dispatches individual unit builds to a **worker** reached
over SSH. The worker is not a service. The client starts a short-lived
`yoe worker --stdio` process over SSH for each build session, and the worker's
state between sessions is files on disk.

The running example is `ceres` (x86_64 client) and `vesta.local` (arm64 worker,
12 cores, Docker).

## Goals

- arm64 package builds started on ceres run natively on vesta, with no change to
  units, classes, or `PROJECT.star`.
- The result is the same package the client would have built locally: the same
  unit hash, signed with the client's key, published into the client's repo.
- Logs stream back live, so the CLI, `executor.log`, and the TUI behave as they
  do for local builds.
- Nothing runs on the worker between sessions. It needs only `sshd`, Docker, and
  a user with Docker access.
- Failures are loud. A hash mismatch, a lost connection, or a missing dependency
  stops the build with a clear error instead of falling back silently.

## Non-goals for v1

- Image assembly on the worker. Images stay on the client (see
  [Image units](#image-units)).
- A long-running daemon, mDNS discovery, or several clients sharing one worker
  workspace at once.
- Using the worker's store as a LAN cache for other machines.
- Cross-compilation. Workers build natively, consistent with yoe's native-only
  rule. Cross-compiling the `yoe` Go binary itself for the worker is a different
  matter, covered under [Worker binary](#worker-binary).

## Configuration

Builders belong to a machine, not a project, so they live in the per-developer,
uncommitted `local.star`:

```python
builder(
    name = "vesta",
    host = "vesta.local",   # anything ssh accepts: user@host, an ssh_config alias
    arch = "arm64",
    jobs = 3,               # concurrent unit builds on this worker
    dir = "/data/yoe-worker",   # everything yoe writes on the worker
)
```

All fields are required. `jobs` counts unit builds, not cores: each build still
gets the worker's full `$NPROC`. Several `builder()` calls may name different
hosts. In v1, one builder per arch is allowed, and a second one for the same
arch is an error.

`dir` is an absolute path on the worker, and it must already exist and be
writable by the SSH user. yoe does not create it. A missing or unwritable `dir`
ends the session with an error that names the path, which catches a typo before
anything lands in the wrong place. Choosing the dir matters because a worker's
build dirs grow as large as `build/` on the client, and on many machines the
home filesystem is the wrong place for that. Everything yoe writes on the worker
goes under `dir`, so removing it fully resets the worker. Docker's own storage
(images and layers under Docker's root dir) is outside `dir` and is not managed
by yoe.

`yoe build --local` ignores configured builders for one run. `yoe config` lists
the configured builders.

## Routing

The client decides per unit, at schedule time. A unit is dispatched to a builder
when all of these hold:

1. Its sandbox arch differs from the client's host arch. For
   `container_arch = "target"` that is the target arch; units with
   `container_arch = "host"`, such as `go_binary`, run natively on the client
   and stay local.
2. A builder is configured for that arch.
3. Its class is not `image` or `container`.

Everything else builds locally, as today. A dispatched unit is otherwise an
ordinary node in the DAG. It waits for its dependencies, and its dependents wait
for it.

Remote slots are a separate pool from the local `--parallel` semaphore, sized by
the builder's `jobs`. A project with both host-arch tools and arm64 packages
keeps both machines busy.

### Container units

`container`-class units produce a Docker image in a local daemon, not a package,
so they are never dispatched. Each side builds the container images it needs on
demand, from the same unit definition. The worker builds the arm64 toolchain
image natively the first time a job needs it. The client builds its own copy
only if it runs arm64 work locally, such as image assembly.

### Image units

Image units stay on the client in v1. They assemble inside the arm64 toolchain
container under QEMU, as they do today. For Alpine images this is mostly I/O
(`apk add`, `mkfs`, `sfdisk`), and emulation adds modest overhead. Debian and
Ubuntu images run package maintainer scripts under `mmdebstrap`, where emulation
costs more. Building images remotely is the first follow-up (see
[Future work](#future-work)).

## Session lifecycle

1. **Connect.** The client runs
   `ssh <host> <dir>/bin/yoe-<id> worker --stdio --dir <dir>`, uploading the
   binary first if it is missing. The session is the SSH channel's stdin and
   stdout. stderr is reserved for worker diagnostics and is copied into the
   client's output.
2. **Hello.** The worker reports its yoe version, the SHA-256 of its own
   executable, its arch, and Docker availability. Any mismatch with what the
   client expects ends the session with an error.
3. **Project sync.** The client sends a manifest of the project files the worker
   needs to evaluate the project. The worker requests only the blobs it lacks.
4. **Jobs.** The client sends build jobs as units become ready. Several run
   concurrently, up to `jobs`.
5. **Close.** When the build finishes, the client sends `bye`, and the worker
   exits. If the channel closes without `bye`, the worker treats it as a cancel.
   It stops every container it started, marks in-flight builds `cancelled`, and
   exits. It never leaves orphaned containers behind.

Ctrl-C on the client sends `cancel` for in-flight jobs, then `bye`.

## Worker binary

The client and worker must run the same yoe build. Starlark evaluation, hashing,
and the executor are all part of the binary, and the hash check below only means
something when both sides compute it the same way. There is no protocol version
negotiation. Identical binaries are the contract.

- The binary's `<id>` is the yoe version string plus the SHA-256 of the
  worker-arch binary.
- yoe is built with `CGO_ENABLED=0`, so building it for another arch is a plain
  `GOARCH` build. For a development build, `yoe_build` in `envsetup.sh` also
  produces the worker-arch binary beside `yoe` (for example `yoe-Linux-arm64`).
  The client looks for it there. If it is missing, the error says how to build
  it.
- For a release build, the client downloads the matching per-arch release binary
  once, checks it against the release's `checksums.txt`, and keeps it in its
  per-user cache (`~/.cache/yoe/bin/`). From there, a release build follows the
  same path as a development build.
- The client always supplies the binary. The worker never downloads it, because
  development builds have no release asset to download, so the upload path is
  needed regardless. Using it for every build keeps one code path and one place
  where the expected hash is known. A copy over the LAN is also faster than a
  download, and it adds no dependency on GitHub at session start.

### Upload

The upload runs before any worker exists, so it uses plain SSH and a POSIX shell
on the worker:

1. The client checks whether `<dir>/bin/yoe-<id>` exists and is executable.
2. If not, it streams the binary into a temporary file in `<dir>/bin/`, makes it
   executable, and renames it into place. A dropped connection therefore never
   leaves a partial binary that a later session would trust.
3. The client starts the worker from that path. In `hello`, the worker reports
   its version and the SHA-256 of its own executable, and the client ends the
   session if either differs from what it expects.

Uploaded binaries are kept in `<dir>/bin/` and reused by later sessions.

## Worker workspace

Each client project gets its own workspace on the worker:

```
<dir>/
├── bin/yoe-<id>
└── projects/<project-id>/
    ├── .lock              # one session at a time
    ├── PROJECT.star, units/, local.star, ...   # synced from the client
    ├── cache/
    │   ├── modules/       # synced from the client, never fetched
    │   └── objects/       # sources fetched by the worker
    └── build/<distro>/<unit>.<scope>/   # same layout as the client
```

`<project-id>` is derived from the client's host name and the project's absolute
path, so two checkouts on the client never share a workspace.

The workspace is a normal yoe project directory, and the worker builds a unit
with the same `buildOne` path a local build uses. `AssembleSysroot` finds
dependencies by build-dir path, so once a dependency's `sysroot-stage/` is
present at its usual location, the existing code assembles the sysroot without
change.

A second session for a workspace that is already locked fails at once with a
message naming the holder. v1 does not queue.

## Project sync

The worker must see exactly the project the client sees, including modules in
dev mode and uncommitted edits.

- The manifest lists every file under the project root except `build/`, the
  package repo, and `cache/` (other than `cache/modules/`), with each file's
  mode and SHA-256. Git metadata under `cache/modules/*/.git` is excluded.
  Evaluation needs only the tree.
- Blobs are transferred once and kept in a content-addressed blob store in the
  workspace. Later sessions send only what changed.
- The worker writes the tree to match the manifest exactly, deleting files the
  manifest no longer lists.
- The worker never syncs modules itself. Module fetch and reset are disabled in
  worker mode. A pin-mode sync would otherwise reset the shipped trees.

## Jobs

A job names `unit`, `arch`, `machine`, `distro`, and the client's computed
`hash`, plus the project commit the client would stamp into the package.

1. **Hash check.** The worker evaluates the synced project and computes the
   unit's hash itself. If it differs from the client's, the job fails, and both
   hashes appear in the error. This catches any drift between the two sides, and
   it means jobs never have to serialize Starlark `fn` steps.
2. **Dependencies.** For every transitive dependency, the worker checks for a
   `sysroot-stage/` whose recorded hash matches its own evaluation. For any that
   are missing, it requests the staged tree from the client by `(unit, hash)`.
   Most arm64 dependencies are already on the worker from earlier jobs. The ones
   it requests are usually units the client built locally.
3. **Sources.** The worker fetches upstream sources into its own `cache/`, with
   the project's `source_mirrors` applied as usual. For a dev-mode unit, the
   client sends its `src/` working tree, including `.git`, because the hash
   covers that tree's state. The worker uses it as is.
4. **Build.** The worker runs the build with no signer. `build.log` lines stream
   back to the client as they are written.
5. **Result.** On success, the worker returns the unsigned package files, the
   unit's `sysroot-stage/` as a compressed tar, and `build.json`.

### Completing a job on the client

- The client signs each `.apk`. The signature covers the control stream, so
  signing an unsigned package adds the signature stream in front without
  touching the rest. `.deb` packages carry no per-package signature: the client
  signs the repo index as it does today.
- Packages are published into the client's repo, and the index is refreshed on
  the usual schedule.
- The staged tree is unpacked into the unit's `sysroot-stage/` on the client, so
  local dependents assemble their sysroots as if the unit had built locally.
- The client writes `build.json` with the worker's timings and status, plus
  `builder` and `remote_dir` fields. The TUI shows the builder name for remote
  units.

### Failures

On failure, the worker returns `build.log`, `executor.log`, and `build.json`,
and the client writes them to the unit's local build dir. `src/`, `destdir/`,
and `sysroot/` stay on the worker. The client's error message names the remote
build dir (for example
`vesta.local:/data/yoe-worker/projects/<id>/build/alpine/foo.arm64/`), so the
diagnose-from-disk workflow still applies over SSH.

Failure propagation in the DAG is unchanged. Dependents of a failed remote unit
are blocked, exactly as for a local failure.

## Protocol

The protocol is framed messages over the SSH stream. Each frame is a 4-byte
big-endian length, a JSON header, and an optional binary payload whose length
the header states. Large payloads (blobs, tars, packages) are split into chunked
frames, so a log line never waits behind a multi-gigabyte transfer. Every frame
carries a `job` id, or none for session-level messages.

| Message      | Direction       | Purpose                                              |
| ------------ | --------------- | ---------------------------------------------------- |
| `hello`      | both            | Identity, arch, Docker status                        |
| `manifest`   | client → worker | Project file list with hashes                        |
| `need-blobs` | worker → client | Hashes the worker lacks                              |
| `blob`       | client → worker | File content                                         |
| `synced`     | worker → client | Project tree matches the manifest                    |
| `job`        | client → worker | Build one unit                                       |
| `need-stage` | worker → client | Missing dependency `sysroot-stage` by `(unit, hash)` |
| `stage`      | client → worker | Staged tree, compressed tar                          |
| `need-src`   | worker → client | Dev-mode `src/` for a unit                           |
| `src`        | client → worker | Source tree, compressed tar                          |
| `log`        | worker → client | Build output chunk                                   |
| `result`     | worker → client | Status, `build.json`, and on success the artifacts   |
| `cancel`     | client → worker | Stop one job                                         |
| `bye`        | client → worker | End the session                                      |

Compression is zstd.

## Testing

- **Protocol and executor tests** run the worker as a local subprocess over a
  pipe, with no SSH, through a `host = "local"` builder used only by tests. A
  test option forces dispatch for host-arch units, so x86_64 CI exercises the
  full job path.
- **Hash-mismatch, disconnect, and cancel tests** cover the loud-failure paths:
  a modified project file on the worker side, a channel closed mid-job, and a
  cancelled job leaving no running containers.
- **End-to-end:** in `testdata/e2e-project`, build an arm64 image on ceres with
  vesta configured, then confirm the image matches a QEMU-only build. That means
  the same unit hashes and the same package contents, apart from signatures and
  timestamps.

## Prior art

### Bazel and Buck2 remote execution

Bazel and Buck2 share one protocol, the Remote Execution API (REAPI). This
design takes its content-addressed transfer and differs in most other places.

**Shared:**

- **Upload only what is missing.** The client sends digests, and the server
  names the ones it lacks. `manifest` and `need-blobs` follow REAPI's
  `FindMissingBlobs` and `BatchUpdateBlobs`.
- **The client owns the graph.** The remote side runs work units and does no
  scheduling.
- **Routing by platform.** REAPI routes on platform properties such as CPU
  architecture. This design routes on `arch`.
- **Results identified by hash.** A result's identity comes from its inputs.

**Different:**

| Aspect              | REAPI (Bazel, Buck2)                                                        | This design                                                                               |
| ------------------- | --------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------- |
| Unit of work        | One action, such as compiling one file                                      | One unit build: fetch, configure, compile, install, package                               |
| Worker knowledge    | None; the action is a full argv, env, input tree, and output list           | Evaluates the Starlark project with the identical yoe binary                              |
| Hermeticity         | Declared inputs only, no network                                            | Fetches sources from upstream; inputs are staged sysroots, sources, and a container image |
| Cache key           | Digest of the actual input files, so identical outputs stop a rebuild early | Unit hash of the recipe and dependency hashes, with no early cutoff                       |
| Shared result cache | Built in, keyed by action digest                                            | Not in v1; the planned LAN cache fills this role                                          |
| Transport           | Persistent gRPC services: scheduler, storage, worker pool                   | One SSH stdio session per build; nothing runs between sessions                            |
| Outputs             | Returned as digests; the client downloads only what it needs                | Returned right away, since local dependents and image assembly need them                  |

The largest difference is the worker. A REAPI worker is generic because each
action is just a command with explicit inputs. A yoe unit's tasks include
Starlark `fn` steps and executor logic (sandboxing, containers, packaging) that
do not reduce to an argv. So the worker runs yoe itself, and the
[hash check](#jobs) takes the place of a fully specified action.

Running on existing REAPI servers (Buildbarn, NativeLink, BuildBuddy) would mean
expressing each unit as one hermetic action. The command would be `yoe` inside
the build container, and the inputs would be the project tree, the staged
sysroots, and pre-fetched sources, with network access disabled. That is
possible, but making builds hermetic is substantial work of its own, so it is
outside v1.

### Nix distributed builds

Nix distributed builds (`--builders ssh://host aarch64-linux`) are the closest
match to this design:

- Work is one derivation at a time, routed by system type.
- The session runs over SSH stdio (`nix-daemon --stdio` through the `ssh-ng`
  store protocol), with no extra service on the builder.
- The client copies over the inputs the builder lacks, and copies the outputs
  back.

Nix sends the fully evaluated derivation, so the builder never evaluates Nix
code. This design syncs the project and evaluates it again on the worker,
because Starlark `fn` steps cannot be sent as data.

### What this design takes from them

- **Store layout.** The worker's blob and package stores use the same
  content-addressed layout as the planned cache, so the LAN cache can serve them
  later without conversion.
- **Early cutoff.** REAPI's model of keying on actual input files is the
  clearest reference for the early-cutoff question in
  [Caching](../caching.md#early-cutoff-the-main-open-design-decision).

## Future work

- **Remote image assembly.** The client sends the signed repo index and the
  packages the worker lacks. The worker assembles the image and returns it
  compressed, preserving sparseness. This matters most for Debian and Ubuntu
  images.
- **`yoe worker serve`.** A daemon on the same protocol over TCP with
  authentication, mDNS advertisement (`_yoe-builder._tcp`), and per-workspace
  queuing for several clients.
- **LAN cache.** Serve the worker's packages as a cache level that any machine
  can pull from by hash, connecting to the cache levels in
  [Caching](../caching.md).
- **Fetching failed build dirs.** A command that copies a failed remote build
  dir back to the client on request.

## Open questions

- Where should the worker's source cache live: per workspace, or shared across
  workspaces on the worker? Shared saves bandwidth, but it needs the same
  concurrent-fetch locking the client's cache has.
