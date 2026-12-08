# Android Verified Boot 2.0 for the system slots (43-phone-partitions.md
# §7.1): the "vbmeta" image type is the slot's vbmeta image, signed with
# Kario's AVB key (PHONE_AVB_KEY, yocto/ota-keys.sh's development one or a
# product's), with the root slot's hashtree descriptor (the slot image of
# phone-verity, its tree and salt) and, where the image has phone-abboot's
# boot image, its hash descriptor; the rollback index is the release's
# (PHONE_VERSION; 0 for a development build). Included descriptors, not
# chained partitions: one key signs the boot image and the root together,
# which are always written together, and the root slot keeps the layout
# RAUC and the incremental updates write (no footer at its end).
# files/phone-avb.py makes the image and checks it with avbtool
# verify_image against the slot and the boot image; phone-initramfs checks
# it again before it maps a slot (slot-avb). The image goes into the
# factory state partition as both slots' vbmeta_<slot>.img.
# A product's key may stay in a PKCS#11 token instead (PHONE_AVB_PKCS11_URI,
# RFC 7512 with pin-source=file:..., never the PIN itself; the token's
# library PHONE_AVB_PKCS11_MODULE): it signs through OpenSSL's pkcs11
# provider, and phone-ota's avb.pub.pem in PHONE_OTA_KEYS must be the
# token's public key (`phone-avb.py pubkey` writes it).
#
#   IMAGE_CLASSES += "phone-verity phone-avb"
#   IMAGE_FSTYPES += "ext4.verity vbmeta"

PHONE_OTA_KEYS ??= "${TOPDIR}/../ota-keys"
PHONE_AVB_KEY ??= "${PHONE_OTA_KEYS}/avb.key.pem"
PHONE_AVB_PKCS11_URI ??= ""
PHONE_AVB_PKCS11_MODULE ??= ""
PHONE_AVB_SCRIPT = "${@bb.utils.which(d.getVar('BBPATH'), 'files/phone-avb.py')}"
PHONE_VERSION ??= ""
# The root pair and the boot pair without their slot suffix, the board's
# (tools/sku.py writes PHONE_ROOT_SLOTS and PHONE_BOOT_SLOTS into the SKU's
# kas overlay); the emulator's disk without them.
PHONE_AVB_ROOT ??= "${@(d.getVar('PHONE_ROOT_SLOTS') or 'rootfs_a').split()[0].rsplit('_', 1)[0]}"
PHONE_AVB_BOOT ??= "${@(d.getVar('PHONE_BOOT_SLOTS') or 'boot_a').split()[0].rsplit('_', 1)[0]}"
PHONE_AVB_ABBOOT = "${@'abboot' if 'abboot' in (d.getVar('IMAGE_FSTYPES') or '').split() else ''}"

IMAGE_TYPES += "vbmeta"
IMAGE_TYPEDEP:vbmeta = "ext4.verity ${PHONE_AVB_ABBOOT}"
do_image_vbmeta[depends] += "avbtool-native:do_populate_sysroot openssl-native:do_populate_sysroot \
    ${@'pkcs11-provider-native:do_populate_sysroot' if d.getVar('PHONE_AVB_PKCS11_URI') else ''}"
do_image_vbmeta[vardeps] += "PHONE_VERSION PHONE_AVB_ROOT PHONE_AVB_BOOT PHONE_AVB_ABBOOT PHONE_AVB_PKCS11_URI PHONE_AVB_PKCS11_MODULE"
# bitbake hashes only the entries marked True. The public key always exists
# and stands for the private one, which may be in a token instead.
do_image_vbmeta[file-checksums] += "${PHONE_AVB_SCRIPT}:True ${PHONE_AVB_KEY}:False ${PHONE_OTA_KEYS}/avb.pub.pem:True"

IMAGE_CMD:vbmeta() {
	index=$(python3 ${PHONE_AVB_SCRIPT} rollback-index "${PHONE_VERSION}")
	boot=""
	if [ -n "${PHONE_AVB_ABBOOT}" ]; then
		boot="--boot ${IMGDEPLOYDIR}/${IMAGE_NAME}.abboot --boot-name ${PHONE_AVB_BOOT}"
	fi
	if [ -n "${PHONE_AVB_PKCS11_URI}" ]; then
		set -- --pkcs11-uri "${PHONE_AVB_PKCS11_URI}" --pkcs11-module "${PHONE_AVB_PKCS11_MODULE}"
	else
		set -- --key "${PHONE_AVB_KEY}"
	fi
	python3 ${PHONE_AVB_SCRIPT} vbmeta --avbtool avbtool "$@" --trusted-key ${PHONE_OTA_KEYS}/avb.pub.pem \
		--rollback-index $index \
		--slot ${IMGDEPLOYDIR}/${IMAGE_NAME}.ext4.verity --root-name ${PHONE_AVB_ROOT} $boot \
		--work ${WORKDIR}/phone-avb --out ${IMGDEPLOYDIR}/${IMAGE_NAME}.vbmeta
	if [ -d ${IMGDEPLOYDIR}/${IMAGE_NAME}.state ]; then
		for s in a b; do
			cp ${IMGDEPLOYDIR}/${IMAGE_NAME}.vbmeta ${IMGDEPLOYDIR}/${IMAGE_NAME}.state/vbmeta_$s.img
		done
	fi
}
