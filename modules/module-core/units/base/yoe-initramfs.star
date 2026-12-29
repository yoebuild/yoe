# yoe-initramfs: the initramfs that boots a machine through yoe-init. It
# holds yoe-init as /init, busybox for the rescue shell and hook scripts,
# e2fsprogs and dosfstools for checking and formatting partitions, and the
# machine's files under /etc: yoe-init.json, hook scripts, the splash logo,
# and the project's update public key.
#
# The output is one uncompressed cpio archive. The machine's kernel embeds
# it (kernel(initramfs = "yoe-initramfs")) and compresses it as part of the
# kernel build, so the kernel image is the only boot artifact.
#
# Registered only for machines that set yoe_init, since the archive carries
# that machine's configuration.
#
# The unit is an Alpine unit on every project: Zig, which yoe-init builds
# with, comes from the Alpine feed, and yoe-init removes the initramfs
# before it starts the installed system, so the archive's libc never meets
# the root filesystem's. A Debian or Ubuntu kernel embeds this same archive
# through cross_distro_deps.

_mc = getattr(ctx, "machine_config", None)
_yoe_init = getattr(_mc, "yoe_init", None) if _mc != None else None

_signing_key = getattr(ctx, "update_signing_key", "")

_PACKAGES = ["busybox", "e2fsprogs", "dosfstools", "yoe-init"]

def _stage_machine_files(signing_key):
    """Stage the machine's hooks, logo, and public key under $DESTDIR/stage.

    These run on the host as the build user; the privileged step below
    copies the tree into the initramfs and removes it.
    """
    for stage, files in _yoe_init.hooks.items():
        for f in files:
            install_host_file(
                src = f,
                dest = "stage/etc/yoe-init/hooks/%s/%s" % (stage, f.split("/")[-1]),
                mode = 0o755,
            )
    if _yoe_init.logo:
        splash_logo(src = _yoe_init.logo, dest = "stage/etc/yoe-init/logo")

    # With a key in place yoe-init requires a signed bundle. Without one
    # the directory stays empty and unsigned bundles are accepted.
    if signing_key:
        update_public_key(signing_key = signing_key, dest = "stage/etc/yoe-init/keys/update.pub")

def _build_initramfs(config_json, signing_key):
    run("rm -rf $DESTDIR/stage && mkdir -p $DESTDIR/stage")
    _stage_machine_files(signing_key)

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
cp -r $DESTDIR/stage/. $root/
rm -rf $DESTDIR/stage
chown -R 0:0 $root/etc/yoe-init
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
        distro = "alpine",
        license = "Apache-2.0",
        description = "Initramfs that boots the machine through yoe-init",
        deps = ["toolchain", "yoe-init"],
        distro_deps = {
            "alpine": ["busybox", "e2fsprogs", "dosfstools", "cpio"],
        },
        container = "toolchain",
        container_arch = "target",
        # The build installs its packages from the project repo.
        needs_repo = True,
        # The configuration is passed as a unit field so a change to the
        # machine's layout or yoe_init settings changes this unit's hash.
        yoe_init_config = _yoe_init.config_json,
        # The same holds for the contents of the hook scripts and the logo,
        # and for the choice of signing key.
        yoe_init_assets = _yoe_init.assets_hash,
        update_signing_key = _signing_key,
        update_key_id = getattr(ctx, "update_key_id", ""),
        tasks = [
            task("build", fn = lambda: _build_initramfs(_yoe_init.config_json, _signing_key)),
        ],
    )

_register()
