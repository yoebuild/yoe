# yoe-initramfs: the initramfs that boots a machine through yoe-init. It
# holds yoe-init as /init, busybox for the rescue shell, e2fsprogs for
# checking and formatting partitions, and the machine's /etc/yoe-init.json.
#
# The output is one uncompressed cpio archive. The machine's kernel embeds
# it (kernel(initramfs = "yoe-initramfs")) and compresses it as part of the
# kernel build, so the kernel image is the only boot artifact.
#
# Registered only for machines that set yoe_init, since the archive carries
# that machine's configuration.

_mc = getattr(ctx, "machine_config", None)
_yoe_init = getattr(_mc, "yoe_init", None) if _mc != None else None

_PACKAGES = ["busybox", "e2fsprogs", "yoe-init"]

def _build_initramfs(config_json):
    # One privileged step: apk needs root to chroot into the staging tree
    # for busybox's install script, and the tree lives in the container's
    # /tmp so root-owned files never land in the unit's destdir. Only the
    # finished archive does.
    #
    # The archive is reproducible: entries are sorted, timestamps are zero,
    # and cpio --reproducible renumbers inodes and ignores device numbers.
    # cpio comes from the Alpine feed through the sysroot; a privileged step
    # runs with the container's own PATH, so it is called by full path.
    run("""
set -e
root=/tmp/yoe-initramfs
rm -rf $root
mkdir -p $root/etc/apk/keys
cp $YOE_KEYS_DIR/$YOE_KEY_NAME $root/etc/apk/keys/
apk add --root $root --initdb --no-network --no-cache -X $REPO %s
rm -rf $root/etc/apk $root/lib/apk $root/usr/lib/apk $root/var/cache
mkdir -p $root/dev $root/proc $root/sys $root/run $root/newroot
mkdir -p $root/etc/yoe-init/keys $root/etc/yoe-init/hooks
ln -sf usr/sbin/yoe-init $root/init
cat > $root/etc/yoe-init.json <<'YOE_INIT_EOF'
%sYOE_INIT_EOF
find $root -exec touch -h -d @0 {} +
mkdir -p $DESTDIR/usr/share/yoe-init
(cd $root && find . | LC_ALL=C sort |
    /build/sysroot/usr/bin/cpio -o -H newc --reproducible --quiet) \
    > $DESTDIR/usr/share/yoe-init/initramfs.cpio
chown -R --reference=$DESTDIR $DESTDIR/usr
""" % (" ".join(_PACKAGES), config_json), privileged = True)

def _register():
    if _yoe_init == None:
        return
    unit(
        name = "yoe-initramfs",
        version = "1.0.0",
        scope = "machine",
        license = "Apache-2.0",
        description = "Initramfs that boots the machine through yoe-init",
        deps = ["toolchain", "yoe-init"],
        distro_deps = {
            "alpine": ["busybox", "e2fsprogs", "cpio"],
        },
        container = "toolchain",
        container_arch = "target",
        # The build installs its packages from the project repo.
        needs_repo = True,
        # The configuration is passed as a unit field so a change to the
        # machine's layout or yoe_init settings changes this unit's hash.
        yoe_init_config = _yoe_init.config_json,
        tasks = [
            task("build", fn = lambda: _build_initramfs(_yoe_init.config_json)),
        ],
    )

_register()
