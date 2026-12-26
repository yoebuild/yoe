# module-debian — wrapping prebuilt Debian packages

`module-debian` is a yoe module that wraps prebuilt Debian `.deb` files as yoe
units, mirroring the role `module-alpine` plays for Alpine. Where `module-core`
builds packages from upstream source, units in this module fetch a binary `.deb`
from a pinned Debian release, verify its SHA256 against the upstream-signed
`Packages` catalog, and republish it through yoe's project repo. The unit's
"build" is just extracting the deb's `data.tar` into `$DESTDIR`.

The module lives at <https://github.com/yoebuild/module-debian>. Open it to
browse the bootstrap keyring, the in-tree `Packages` snapshots, or to send a PR
adding a new feed/component.

> **Implementation details:** how Debian debs pass through yoe's pipeline
> (`apt_feed`, the InRelease verify path, mmdebstrap-driven image assembly, the
> project repo emitter) live in
> [`docs/specs/2026-05-25-module-debian.md`](https://github.com/yoebuild/yoe/blob/main/docs/specs/2026-05-25-module-debian.md)
> and the matching plan under `docs/plans/`. This doc is the "when to reach for
> it" rubric.

## When to reach for it

The same policy yoe follows for Alpine applies to Debian. The choice between the
two is whether the image targets glibc (Debian) or musl (Alpine); the rest of
the rubric — prefer the distro package, build from source only what defines the
product — is identical.

1. **Prefer the distro package.** `module-debian` ships Debian-native packages
   (`dpkg`, `apt`, `debianutils`, `libc6`/`libc-bin`) and the base userland and
   libraries (`openssl`, `openssh-server`, `curl`, `zlib1g`, `util-linux`, …),
   along with larger stacks such as `python3`, `clang`, and the `linux-image-*`
   lineage when running stock kernels makes sense.
2. **Keep in `module-core` only what defines the product or what the distros do
   not package.** Kernel (when custom), bootloader, init scripts, board-specific
   firmware — these are not packages, they are the distribution. The same source
   units compile against either toolchain via the `container = "toolchain"`
   virtual reference.

## Release branches

Each Debian release lives on its own branch in `module-debian`, named for the
release version. Pin one in `PROJECT.star`:

```python
module("https://github.com/yoebuild/module-debian.git", ref = "13"),
```

| Branch | Debian release | Codename   |
| ------ | -------------- | ---------- |
| `13`   | Debian 13      | `trixie`   |
| `12`   | Debian 12      | `bookworm` |

Version-named branches keep the Debian pin in the same shape as `module-alpine`
(`ref = "3.25"`) and `module-ubuntu` (`ref = "26.10"`), so a project's module
list reads as a set of release pins rather than a mix of versions and branch
names. Inside the module, the codename stays wherever Debian's archive expects
it: the `codename` kwarg on each feed, the `dists/<codename>/` paths the feeds
fetch from, and the `FROM debian:<codename>` line in the toolchain container.

A branch tracks a release, not a point release — `13` follows Debian 13.1, 13.2,
and so on, the same way `module-alpine`'s `3.25` follows Alpine's patch
releases.

## Debian release coupling

The Debian release pinned in `MODULE.star` (`_DEBIAN_CODENAME`, feeding every
feed's `codename` kwarg) **must** match the `FROM debian:<release>` line in
`@module-debian//containers/toolchain-debian-13/Dockerfile`.

The coupling matters for three reasons:

- **glibc ABI.** Source units that link against headers/libs from the toolchain
  container produce binaries that need a matching glibc on the target rootfs.
  Mixing `bookworm-slim` headers with `trixie` runtime libs is a silent ABI
  mismatch.
- **Signing keys.** Each Debian release has its own archive signing key, and the
  in-tree `keys/debian-archive-keyring.gpg` is what `yoe update-feeds` verifies
  against. Bumping the release without rotating the bootstrap keyring produces
  an `untrusted key` error at first `update-feeds` after the bump.
- **Cache invalidation.** Source units cache by hash; switching the toolchain
  container's `FROM` tag rolls every hash through it. Plan the bump for a full
  rebuild cycle.

## Trust chain

```
sources.list.d/<project>.sources
  ├── Signed-By: /etc/apt/keyrings/<project>.gpg
  └── URIs: https://<host>/<project>/debian

apt fetch InRelease
  → gpg verify against /etc/apt/keyrings/<project>.gpg
  → REJECT if Valid-Until expired
apt fetch Packages
  → SHA256 verified against InRelease
apt fetch <pkg>.deb
  → SHA256 verified against Packages
  → install + run maintainer scripts via dpkg
```

The project repo is regenerated every time a unit changes; the InRelease is
re-signed each emit. `Valid-Until` defaults to 30 days, configurable per-project
— short enough to bound rollback windows, long enough for disconnected
development. Embedded fleets with strict security cadence may want a shorter
window; offline-tolerant fleets may want longer. The trade-off is
fleet-specific; pick a value that matches your update cadence and ability to
push fresh InRelease files when needed.

Repository URLs must be HTTPS. yoe validates this at project evaluation time; an
`http://` URL in a `apt_feed(...)` call fails fast with a clear error. Plaintext
mirrors expose the trust chain to MITM injection — the bootstrap keyring's job
is to verify what the mirror says, but the mirror can't be trusted to deliver
bytes faithfully without TLS.

## Maintainer playbook

Debian removes superseded package versions from the mirror at each point
release, so a checked-in `Packages` snapshot that falls behind names packages
the mirror no longer serves, and builds that need them fail with HTTP 404.
module-debian's `Update Feeds` GitHub workflow runs `yoe update-feeds` on each
release branch daily and pushes any change, so the snapshots stay current
without manual work. The workflow fails visibly on a signature error, which is
the case that still needs a maintainer (step 3 below).

To refresh by hand, the flow mirrors `module-alpine`'s. Inside a checked-out
`module-debian`:

1. **Refresh in-tree `Packages` snapshots.** Run `yoe update-feeds` inside the
   module directory. The command peeks `MODULE.star` for every `apt_feed(...)`
   call, fetches each declared suite's `InRelease` from the pinned mirror,
   verifies it against `keys/debian-archive-keyring.gpg` with Valid-Until
   enforcement, fetches per-arch `Packages.xz` (or `Packages.gz` where a suite
   publishes no `.xz`), checks it against the checksum the signed `InRelease`
   lists, decompresses, and atomically writes the result into
   `feeds/<name>/<arch>/Packages`. Writes only — review with `git diff feeds/`
   and commit when ready.
2. **Push upstream.** yoe's external-module workflow (CLAUDE.md) fetches a
   pinned ref on every build, so the new `Packages` snapshot needs to land on
   the canonical remote before the next consumer's `yoe build` will see it.
3. **Key rotation.** When Debian rotates a release signing key — typically when
   a new stable ships — `yoe update-feeds` will refuse the new key until its
   fingerprint is in `keys/allowed-fingerprints`. Verify the fingerprint against
   <https://ftp-master.debian.org/keys.html>, then either edit
   `allowed-fingerprints` directly or use
   `yoe update-feeds --allow-key-update=<fpr>` to append it in one step.

## Declaring a feed

In `MODULE.star`:

```python
apt_feed(
    name = "main",
    url = "https://deb.debian.org/debian",
    suite = "trixie",       # the dists/<suite> path this feed fetches from
    codename = "trixie",    # the release these packages are built for
    component = "main",
    arches = ["amd64", "arm64"],
    index = "feeds/main",
    keyring = "keys/debian-archive-keyring.gpg",
)
```

### `suite` and `codename` are different values

A feed declares both, and they answer different questions. `suite` is a path
segment: the `<suite>` in `dists/<suite>/<component>/binary-<arch>/Packages`.
`codename` is release identity: which upstream release the packages are built
against, and therefore which glibc ABI they carry.

They coincide for a base feed like the one above, but they are not
interchangeable. Debian publishes one release under several suites — its own
`InRelease` for `dists/trixie` reports `Suite: stable` and `Codename: trixie`,
`dists/stable` serves the identical tree, and `dists/trixie-security` is the
same release's security pocket. A third-party repository is under no obligation
to use Debian's vocabulary at all: the Arduino BSP repo publishes one channel at
`dists/stable` whose `InRelease` reports `Origin: Arduino`, `Codename: stable`,
with no claim about any Debian release.

So a vendor overlay feed declares the release its packages are ABI-coupled to,
which the repository metadata cannot tell yoe:

```python
apt_feed(
    name = "arduino",
    distro = "debian",
    url = "https://apt-repo.arduino.cc",
    suite = "stable",       # the vendor's own channel name
    codename = "trixie",    # what those packages are actually built against
    component = "main",
    ...
)
```

Because a symbolic suite name moves — `dists/stable` becomes the next release
the day it ships — a base feed should always name a codename in its `suite`
rather than an alias. Only `codename` is load-bearing for release identity.

Each call registers a `SyntheticModule` named `<parent>.<component>` (e.g.
`debian.main`, `debian.contrib`, `debian.non-free`) — matching alpine's
`alpine.main` / `alpine.community` shape. Neither `suite` nor `codename` appears
in the module name: the suite selects which on-disk `Packages` file is parsed,
the codename is checked for agreement across feeds, and neither has a
disambiguating role at the module level. Units materialize lazily as the runtime
closure references them, so a project pulling in `openssh-server` parses about a
thousand entries on the way to its closure — not the full 60k-entry catalog. See
[Catalog and Materialization](catalog.md) for the resolver-side mechanics (how
synthetic modules differ from real modules, lazy-Lookup contract, and the
working-set sizes the resolver operates at).

Separate feeds compose: a vendor BSP repo gets its own `apt_feed(...)` call,
with the same codename and its own suite, component, and mirror. The closure
walker consults feeds in declaration order; first match wins.

### Security and updates suites

Debian publishes fixes between point releases in two more suites of the same
release: `trixie-security` (on `security.debian.org`) and `trixie-updates`. A
feed declared with `extends` adds one of these to a base feed:

```python
apt_feed(
    name = "main-security",
    distro = "debian",
    url = "https://security.debian.org/debian-security",
    suite = "trixie-security",
    codename = "trixie",
    component = "main",
    arches = ["amd64", "arm64"],
    index = "feeds/main-security",
    keyring = "keys/debian-archive-keyring.gpg",
    extends = "main",
)
```

A pocket registers no module of its own. Looking up a package in `debian.main`
checks `main` and every feed that extends it, and picks the highest version, as
apt does; the `.deb` is fetched from the suite that carries that version. A
package that exists only in a pocket, such as a kernel with a new ABI, resolves
through `debian.main` too. A pocket must follow its base feed in `MODULE.star`
and share its distro, codename, and component.

module-debian declares the security and updates suites for every component, so
images get Debian's fixes as soon as the daily feed refresh picks them up.

## Verifying a Debian image

End-to-end verification — does the image actually boot? — runs against the
`debian-base-image` fixture under `testdata/e2e-project/`. The fixture targets
the smallest closure that boots in QEMU and accepts SSH: kernel, init,
networking, openssh-server.

`prefer_modules` is scoped per consuming distro, so an alpine pin never bleeds
into a debian closure. The fixture builds out of the box on a mixed-distro
project.

```sh
cd testdata/e2e-project

# 1. Refresh the in-tree Packages files if upstream has moved since the
#    cached snapshot was taken. Safe to skip on a clean check-out.
yoe update-feeds

# 2. Build the image. This pulls every artifact's .deb from the cached
#    bookworm feed, builds toolchain-debian-13 on first run, installs the
#    closure into the rootfs with `mmdebstrap` (apt + dpkg in one pass,
#    running maintainer scripts), stages the project APT keyring + deb822
#    sources file, and writes a bootable disk image. Expect ~5–10 min
#    on first run (toolchain build); subsequent runs hit the cache.
yoe build debian-base-image

# 3. Boot under QEMU. The fixture's machine config forwards host port
#    2222 → guest port 22 so SSH lands without extra flags.
yoe run debian-base-image

# 4. From another terminal, connect to the running image.
ssh -p 2222 root@localhost
```

If `apt-get update` and `apt-get install` work from inside the booted image
against the project's own repo (`https://<feed-host>/<project>/debian`), the
verification has fully closed: project repo emission, on-device APT trust
staging, and the iterate–deploy–update loop all work end-to-end.

When the build fails or the image won't boot, the failure usually surfaces in
one of these places:

- `mmdebstrap` inside the toolchain container — postinst error in the configure
  log; check whether the package needs network access (see Known limitations).
- Bootloader install — `extlinux` / `syslinux-common` must be present in the
  toolchain-debian-13 Dockerfile so `_install_syslinux_debian` can find
  `/usr/lib/SYSLINUX/mbr.bin`.
- Init startup — kernel and systemd-sysv pull in /sbin/init transitively; if the
  kernel boots but init doesn't run, check that `init` (the symlink package) is
  in the closure.
- SSH not running on first boot — Debian's `openssh-server` package enables
  itself via systemd preset; verify with `systemctl status ssh` on the device
  console.

## Known limitations

Three structural properties of the debian backend that users will encounter
regardless of yoe version. None is a bug or a transitional gap — all are
deliberate trade-offs that the architecture chose, and changing any one is a
substantial follow-up rather than routine work.

- **`mmdebstrap --variant=custom` installs the resolved closure, not Debian's
  base system.** To keep images content-addressed and minimal, yoe tells
  `mmdebstrap` to install exactly the closure yoe resolved (`--variant=custom`)
  rather than the implicit Essential / Priority:required base that `debootstrap`
  and the stock mmdebstrap variants pull in. An image therefore contains only
  what its closure names plus apt's hard-dependency expansion — there is no
  rescue userland, no `Priority: standard` set, unless an image lists it. Three
  consequences follow. All are handled automatically during assembly, but they
  are visible in the log and shape what an image must declare:
  - **The Essential / required userland is seeded explicitly.** Debian
    maintainer scripts assume `sed`, `grep`, `awk`, `find`, `gzip`, `login`, and
    the rest of the Priority:required toolset are present — `libc6`'s own
    preinst calls `sed`. Custom variant pulls none of it implicitly, so the
    image class seeds a fixed Essential + required baseline into every Debian
    image's closure. A package whose maintainer script reaches for a tool
    outside that baseline must add the tool to the image. The baseline also
    includes `udev` and `kmod`, which a systemd system needs but custom variant
    drops: `systemd` only _Recommends_ `udev`, and assembly runs with Recommends
    disabled, so without seeding it the rootfs ships no `systemd-udevd`. That
    leaves every `.device` unit perpetually inactive, and a serial console hangs
    on `dev-<tty>.device` instead of reaching a login prompt; `kmod` supplies
    `/sbin/modprobe` for runtime module loading.
  - **usr-merge is established before extraction.** Custom variant skips the
    `/bin`→`/usr/bin` merge the normal variants set up. A setup-hook creates the
    merged-usr symlinks against the empty target before any package unpacks;
    without it the `usrmerge` package's post-hoc conversion fails inside the
    build chroot.
  - **Configuration is one unordered `dpkg --install --force-depends` pass.**
    The whole closure unpacks and then configures, instead of the staged
    configure-essentials-first bootstrap `debootstrap` performs. The assembly
    log shows benign `ignoring pre-dependency problem` warnings (e.g. systemd
    Pre-Depends on a `libc6` that is unpacked but not yet configured) — dpkg
    proceeds and the configure pass resolves them. A tool provided through
    `update-alternatives` (notably `awk` via `mawk`) can be needed before its
    provider's postinst registers the link, so the image class pre-stages those
    links. A final `dpkg-query` audit fails the build loudly if any package is
    left half-configured, so a genuinely broken closure never ships as a subtly
    incomplete image.

- **Some upstream `.deb` postinsts assume network access.** yoe runs
  `mmdebstrap` under `--network=none` for hash stability and reproducibility — a
  configure pass that reaches out to a DNS resolver, a metadata server, or a
  license-prompt download produces different output depending on what's
  reachable when, which would break the content-addressed cache. Packages whose
  postinsts do this (`cloud-init` provisioning, telemetry agents, license-prompt
  downloaders, a small set of enterprise-software installers) fail loudly during
  image assembly. The narrow set this affects isn't appropriate for embedded
  images anyway; replace with a from-source `module-core` unit if equivalent
  functionality is needed, or carry the package and provide the configuration it
  would have fetched via the project rootfs overlay.

- **One Debian release per project, enforced at evaluation.** Every
  `apt_feed(...)` call for a distro must agree on its `codename` kwarg; the
  resolver errors at load time if it sees `bookworm` and `trixie` declared in
  the same project, naming the two feeds that disagree. The constraint exists
  because the toolchain container
  (`@module-debian//containers/toolchain-debian-13`) pins one Debian release,
  and source units built against that toolchain's headers/libs can't safely mix
  with prebuilt packages from a different release's libc. Feeds may still differ
  in `suite`, so pockets and vendor repos compose freely; it is only the release
  that is pinned. Multi-release support would require a release axis in the
  toolchain cache key and parallel toolchain containers — feasible but out of
  scope today. For most projects this is the correct constraint: a fleet runs
  one Debian release at a time.
