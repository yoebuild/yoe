#!/usr/bin/env bash
# Update test for an image that boots through yoe-init: boot one version in
# QEMU, copy the bundle of the next version to /data/update over SSH, reboot,
# and confirm the new version is running.
#
# Usage: scripts/update-test.sh <distro> [image]
#
# Needs qemu-system-x86_64 and an OpenSSH client on the host. Any earlier QEMU
# run disk for the image is replaced, so the test always starts from a first
# boot. The console log is written to build/update-test-<distro>.log.

set -euo pipefail

if [ $# -lt 1 ]; then
	echo "Usage: $0 <distro> [image]" >&2
	exit 1
fi

distro=$1
image=${2:-dev-image}
machine=qemu-x86_64-yoe-init
ssh_port=2222
# Generous, so a host without /dev/kvm can finish an emulated boot.
boot_timeout=600

root=$(cd "$(dirname "$0")/.." && pwd)
yoe=$root/yoe
cd "$root/testdata/e2e-project"

out=build/$distro/$image.$machine
console=$PWD/build/update-test-$distro.log
next_project=PROJECT-update-test.star
vm_pid=

log() { echo "=== update-test ($distro): $*"; }

fail() {
	echo "update-test ($distro): FAIL: $*" >&2
	exit 1
}

cleanup() {
	status=$?
	rm -f "$next_project"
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

build() { "$yoe" "$@" build -j "$(nproc)" --distro "$distro" --machine "$machine" "$image"; }

version=$(sed -n 's/^    version = "\(.*\)",$/\1/p' PROJECT.star)
[[ $version =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || fail "cannot read a x.y.z version from PROJECT.star (got '$version')"
next=${version%.*}.$((${version##*.} + 1))

log "building $image $version"
build

log "booting $version"
rm -f "$out/$image.run.img"
setsid "$yoe" run --display=false --distro "$distro" --machine "$machine" "$image" \
	</dev/null >"$console" 2>&1 &
vm_pid=$!
wait_for_boot ""
expect_version "$version"

# The guest runs from its own copy of the disk, so the next version can be
# built in place.
log "building $image $next"
sed "s/^    version = \"$version\",\$/    version = \"$next\",/" PROJECT.star >"$next_project"
build --project "$next_project"

log "copying the $next bundle to the guest"
guest mkdir -p /data/update
scp "${ssh_opts[@]}" -P "$ssh_port" "$out/destdir/$image-$next.yupd" root@127.0.0.1:/data/update/
guest sync

log "rebooting to install $next"
# The connection may close before the command returns.
guest reboot || true
wait_for_boot "$boot_id"
expect_version "$next"

log "PASS"
