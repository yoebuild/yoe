#!/usr/bin/env bash
# Update test for an image that boots through yoe-init: boot one version in
# QEMU, copy the bundle of the next version to /data/update over SSH, reboot,
# and confirm the new version is running.
#
# Usage: scripts/update-test.sh [--signed] [--yoe-init <ref>] <distro> [image]
#
#   --signed          Build both versions with an update signing key, and first
#                     confirm that the unit refuses the bundle without its
#                     signature.
#   --yoe-init <ref>  Build yoe-init from this branch, tag, or full commit hash
#                     instead of the release the unit names. The ref is fetched
#                     from $YOE_INIT_REPO, which may be a local checkout;
#                     commit changes there first.
#
# Needs qemu-system-x86_64 and an OpenSSH client on the host, and openssl for
# --signed. Any earlier QEMU run disk for the image is replaced, so the test
# always starts from a first boot. The console log is written to
# build/update-test-<distro>.log.

set -euo pipefail

usage() {
	echo "Usage: $0 [--signed] [--yoe-init <ref>] <distro> [image]" >&2
	exit 1
}

signed=
yoe_init_ref=
while [ $# -gt 0 ]; do
	case $1 in
	--signed) signed=1 ;;
	--yoe-init)
		[ -n "${2:-}" ] || usage
		yoe_init_ref=$2
		shift
		;;
	-*) usage ;;
	*) break ;;
	esac
	shift
done
[ $# -ge 1 ] || usage

distro=$1
image=${2:-dev-image}
machine=qemu-x86_64-yoe-init
ssh_port=2222
# Generous, so a host without /dev/kvm can finish an emulated boot.
boot_timeout=600
yoe_init_repo=${YOE_INIT_REPO:-https://github.com/yoebuild/yoe-init.git}
# A local checkout may be given relative to the caller's directory.
[ ! -d "$yoe_init_repo" ] || yoe_init_repo=$(cd "$yoe_init_repo" && pwd)

root=$(cd "$(dirname "$0")/.." && pwd)
yoe=$root/yoe
cd "$root/testdata/e2e-project"

out=build/$distro/$image.$machine
console=$PWD/build/update-test-$distro.log
# Written for the test and removed when it ends.
project=PROJECT-update-test.star
yoe_init_unit=units/yoe-init-under-test.star
signing_key=build/update-test-signing.pem
yoe_init_version=
vm_pid=

log() { echo "=== update-test ($distro): $*"; }

fail() {
	echo "update-test ($distro): FAIL: $*" >&2
	exit 1
}

cleanup() {
	status=$?
	rm -f "$project" "$yoe_init_unit"
	rmdir units 2>/dev/null || true
	if [ -n "$vm_pid" ]; then
		# QEMU is a child of `yoe run`; stop the whole process group.
		kill -- "-$vm_pid" 2>/dev/null || true
		wait "$vm_pid" 2>/dev/null || true
	fi
	if [ "$status" -ne 0 ] && [ -f "$console" ]; then
		echo "--- last console output ($console) ---" >&2
		tail -n 100 "$console" >&2
	fi
}
trap cleanup EXIT

# Root has no password in dev images, and an update may change the host keys.
ssh_opts=(
	-F /dev/null
	-o BatchMode=yes
	-o ConnectTimeout=5
	-o ServerAliveInterval=5
	-o StrictHostKeyChecking=no
	-o UserKnownHostsFile=/dev/null
	-o LogLevel=ERROR
)

guest() { ssh "${ssh_opts[@]}" -p "$ssh_port" root@127.0.0.1 "$@"; }

# wait_for_boot <previous boot id>: wait until the guest answers over SSH from
# a different boot, and set boot_id to that boot's ID.
wait_for_boot() {
	local previous=$1 deadline=$((SECONDS + boot_timeout))
	while [ "$SECONDS" -lt "$deadline" ]; do
		kill -0 "$vm_pid" 2>/dev/null || fail "QEMU exited"
		if boot_id=$(guest cat /proc/sys/kernel/random/boot_id 2>/dev/null) &&
			[ -n "$boot_id" ] && [ "$boot_id" != "$previous" ]; then
			return
		fi
		sleep 2
	done
	fail "the guest did not answer over SSH within ${boot_timeout}s"
}

expect_version() {
	local running
	running=$(guest '. /etc/os-release && echo "$VERSION_ID"')
	[ "$running" = "$1" ] || fail "expected version $1, but $running is running"
	log "version $running is running"
}

expect_console() { grep -qF "$1" "$console" || fail "expected on the console: $1"; }

# build <version>: build the image and its bundle as that version.
build() {
	local setting=
	[ -z "$signed" ] || setting="\\n    update_signing_key = \"$signing_key\","
	sed "s|^    version = \"$version\",\$|    version = \"$1\",$setting|" PROJECT.star >"$project"
	log "building $image $1"
	"$yoe" --project "$project" build -j "$(nproc)" --distro "$distro" --machine "$machine" "$image"
}

# install_bundle <file>: stage a bundle on the guest and restart it.
install_bundle() {
	guest mkdir -p /data/update
	scp "${ssh_opts[@]}" -P "$ssh_port" "$1" "root@127.0.0.1:/data/update/$image-$next.yupd"
	guest sync
	# The connection may close before the command returns.
	guest reboot || true
	wait_for_boot "$boot_id"
}

# use_yoe_init_ref: add a project unit that replaces the yoe-init unit and
# differs from it only in its source. The commit is given a tag of its own, so
# a branch that has moved is built again and an unchanged one is not.
use_yoe_init_ref() {
	local unit=$root/modules/module-core/units/base/yoe-init.star
	local mirror=$PWD/build/yoe-init-under-test.git
	[ ! -e units ] || fail "$PWD/units exists; the test needs that directory"
	git init -q --bare "$mirror"
	git -C "$mirror" fetch -q --depth 1 "$yoe_init_repo" "$yoe_init_ref" ||
		fail "cannot fetch $yoe_init_ref from $yoe_init_repo"
	yoe_init_version=test-$(git -C "$mirror" rev-parse --short=12 FETCH_HEAD)
	git -C "$mirror" tag -f "$yoe_init_version" FETCH_HEAD >/dev/null
	mkdir units
	sed -e "s|^    source = .*|    source = \"$mirror\",|" \
		-e "s|^    tag = .*|    tag = \"$yoe_init_version\",|" \
		-e "s|-Dversion=[^ ]*|-Dversion=$yoe_init_version|" "$unit" >"$yoe_init_unit"
	log "using yoe-init $yoe_init_ref ($yoe_init_version) from $yoe_init_repo"
}

version=$(sed -n 's/^    version = "\(.*\)",$/\1/p' PROJECT.star)
[[ $version =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || fail "cannot read a x.y.z version from PROJECT.star (got '$version')"
next=${version%.*}.$((${version##*.} + 1))

mkdir -p build
[ -z "$yoe_init_ref" ] || use_yoe_init_ref
if [ -n "$signed" ] && [ ! -f "$signing_key" ]; then
	openssl genpkey -algorithm ed25519 -out "$signing_key"
fi

build "$version"

log "booting $version"
rm -f "$out/$image.run.img"
setsid "$yoe" --project "$project" run --display=false --distro "$distro" --machine "$machine" "$image" \
	</dev/null >"$console" 2>&1 &
vm_pid=$!
wait_for_boot ""
expect_version "$version"
# Only Alpine images carry the yoe-init program in the root filesystem.
if [ -n "$yoe_init_version" ] && [ "$distro" = alpine ]; then
	running=$(guest yoe-init version 2>&1)
	[ "$running" = "yoe-init $yoe_init_version" ] || fail "expected yoe-init $yoe_init_version, got '$running'"
	log "$running is installed"
fi

# The guest runs from its own copy of the disk, so the next version can be
# built in place.
build "$next"
bundle=$out/destdir/$image-$next.yupd

if [ -n "$signed" ]; then
	expect_console "only signed updates are accepted"
	log "offering $next without its signature"
	unsigned=build/update-test-unsigned.yupd
	cp "$bundle" "$unsigned"
	# With the default blocking factor, tar leaves stray data at the end of a
	# bundle, whose length is not a multiple of 10 KiB.
	tar --blocking-factor=1 --delete --file "$unsigned" manifest.sig
	install_bundle "$unsigned"
	rm -f "$unsigned"
	expect_console "rejected: the bundle is not signed"
	expect_version "$version"
fi

log "installing $next"
install_bundle "$bundle"
expect_version "$next"

log "PASS"
