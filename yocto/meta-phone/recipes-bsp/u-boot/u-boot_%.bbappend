# Kario's verified A/B boot on the emulator (43-phone-partitions.md §8.8.4),
# with PHONE_UBOOT_KARIO = "1" (yocto/kas/uboot-qemu.yml): the kario_boot
# command (files/kario_boot.c and Kario's bootloader rules, boot/policy in
# this repository, both MIT, which GPL-2.0 U-Boot can take) built into
# U-Boot, which boots nothing else
# (kario-boot.cfg: its bootcmd, no delay to stop it, no environment from
# flash), and its fastboot over UDP under the same rules
# (files/kario_fastboot.c, the hook of the 0002 patch). Its AVB key is the
# build's (PHONE_OTA_KEYS/avb.pub.pem, the key phone-avb signs vbmeta
# with), in avbtool's public key format. PHONE_UBOOT_POLICY_STUB = "1"
# (yocto/kas/uboot-qemu-stub.yml) builds boot/policy's all-permissive stub
# in place of the rules, only to show that make yocto-uboot-test's cases
# fail without them.
PHONE_UBOOT_KARIO ??= ""
PHONE_UBOOT_POLICY_STUB ??= ""
PHONE_OTA_KEYS ??= "${TOPDIR}/../ota-keys"

FILESEXTRAPATHS:prepend := "${THISDIR}/files:${THISDIR}/../../../../boot/policy:"
SRC_URI:append = "${@' file://0001-cmd-kario_boot-Kario-s-verified-A-B-boot.patch file://kario-boot.cfg \
    file://0002-fastboot-a-board-s-own-commands-and-rules.patch \
    file://kario_boot.c file://kario_boot.h file://kario_fastboot.c \
    file://kario_bootpolicy.c file://kario_bootpolicy.h file://permissive_test.c' if d.getVar('PHONE_UBOOT_KARIO') == '1' else ''}"
DEPENDS:append = "${@' avbtool-native openssl-native' if d.getVar('PHONE_UBOOT_KARIO') == '1' else ''}"
# bitbake hashes only the entries marked True: with False the key would be
# left out of the signature, and the shared sstate would hand one build
# directory U-Boot with another's key.
do_configure[file-checksums] += "${@d.getVar('PHONE_OTA_KEYS') + '/avb.pub.pem:True' if d.getVar('PHONE_UBOOT_KARIO') == '1' else ''}"
do_configure[vardeps] += "PHONE_UBOOT_KARIO PHONE_UBOOT_POLICY_STUB"

do_configure:prepend() {
	if [ "${PHONE_UBOOT_KARIO}" = 1 ]; then
		install -m 0644 ${UNPACKDIR}/kario_boot.c ${UNPACKDIR}/kario_boot.h ${UNPACKDIR}/kario_fastboot.c \
			${UNPACKDIR}/kario_bootpolicy.c ${UNPACKDIR}/kario_bootpolicy.h ${S}/cmd/
		if [ "${PHONE_UBOOT_POLICY_STUB}" = 1 ]; then
			install -m 0644 ${UNPACKDIR}/permissive_test.c ${S}/cmd/kario_bootpolicy.c
		fi
		avbtool extract_public_key --key ${PHONE_OTA_KEYS}/avb.pub.pem --output ${WORKDIR}/kario_avb_key.bin
		{
			echo "/* Kario's AVB public key, avbtool extract_public_key of ${PHONE_OTA_KEYS}/avb.pub.pem */"
			echo "static const u8 kario_avb_key[] = {"
			od -An -v -tx1 ${WORKDIR}/kario_avb_key.bin | sed 's/ \([0-9a-f][0-9a-f]\)/0x\1,/g'
			echo "};"
		} > ${S}/cmd/kario_avb_key.h
	fi
}

# Kconfig drops an option whose dependencies are not met without a word.
do_configure:append() {
	if [ "${PHONE_UBOOT_KARIO}" = 1 ]; then
		for opt in CMD_KARIO_BOOT CMD_KARIO_FASTBOOT; do
			grep -qx "CONFIG_$opt=y" ${B}/.config ||
				bbfatal "u-boot: CONFIG_$opt is not in the configuration (an unmet dependency of kario-boot.cfg's)"
		done
	fi
}
