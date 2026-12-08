// SPDX-License-Identifier: MIT
/*
 * Copyright The Kario Authors
 *
 * kario_boot: Kario's verified A/B boot, the emulator's reference chain of
 * the reference phones' ABL (docs/43-phone-partitions.md §8.8.4). The slot
 * from AOSP's bootloader_control in misc (U-Boot's ab_select_slot), vbmeta
 * and the boot image of that slot verified with libavb against Kario's AVB
 * key built in (kario_avb_key.h), the decisions from Kario's bootloader
 * rules (kario_bootpolicy.c: colour, action, rollback indexes, command
 * line words, the misc record), the lock state and rollback indexes in the
 * store on QEMU's second pflash (a stand-in for RPMB). U-Boot's CFI probe
 * takes each of QEMU virt's 64 MiB banks for 32 MiB (two interleaved
 * x16 chips read as one), so the store is in the second bank's first half. A slot that fails
 * verification on a locked device is marked unbootable and the device
 * resets into the other, as ABL's HandleActiveSlotUnbootable does. When
 * misc's bootloader message says bootonce-bootloader, fastboot under the
 * rules comes first (kario_fastboot.c).
 *
 *   kario_boot <interface> <dev>
 */

#include <android_ab.h>
#include <android_bootloader_message.h>
#include <blk.h>
#include <command.h>
#include <env.h>
#include <flash.h>
#include <malloc.h>
#include <mapmem.h>
#include <memalign.h>
#include <part.h>
#include <vsprintf.h>
#include <asm/unaligned.h>
#include <linux/delay.h>
#include <u-boot/crc.h>
#include <../lib/libavb/libavb.h>

#include "kario_bootpolicy.h"
#include "kario_avb_key.h"
#include "kario_boot.h"

#define MISC_READ 8192
#define ABC_OFFSET offsetof(struct bootloader_message_ab, slot_suffix)
#define BOOT_MAGIC "ANDROID!"
#define BOOT_HEADER 1632

struct kario {
	struct blk_desc *desc;
	struct kbp_store store;
	char boot_part[16];
	size_t boot_loaded;
};

static struct kario k;

static int part(const char *name, struct disk_partition *info)
{
	return part_get_info_by_name(k.desc, name, info) < 0 ? -1 : 0;
}

/* Reads n bytes at byte offset off of a partition, through a block-aligned
 * bounce buffer. */
static int part_read(const struct disk_partition *info, u64 off, size_t n, void *out)
{
	ulong bs = info->blksz, first = off / bs, blocks = (off % bs + n + bs - 1) / bs;
	u8 *b;
	int ret = 0;

	if (!n)
		return 0;
	if (first + blocks > info->size)
		return -1;
	b = malloc_cache_aligned(blocks * bs);
	if (!b)
		return -1;
	if (blk_dread(k.desc, info->start + first, blocks, b) != blocks)
		ret = -1;
	else
		memcpy(out, b + off % bs, n);
	free(b);
	return ret;
}

static int part_write(const struct disk_partition *info, u64 off, size_t n, const void *in)
{
	ulong bs = info->blksz, first = off / bs, blocks = (off % bs + n + bs - 1) / bs;
	u8 *b;
	int ret = -1;

	if (first + blocks > info->size)
		return -1;
	b = malloc_cache_aligned(blocks * bs);
	if (!b)
		return -1;
	if (blk_dread(k.desc, info->start + first, blocks, b) == blocks) {
		memcpy(b + off % bs, in, n);
		if (blk_dwrite(k.desc, info->start + first, blocks, b) == blocks)
			ret = 0;
	}
	free(b);
	return ret;
}

static AvbIOResult read_from_partition(AvbOps *ops, const char *name, int64_t offset, size_t num_bytes,
				       void *buffer, size_t *out_num_read)
{
	struct disk_partition info;
	u64 size;

	if (part(name, &info))
		return AVB_IO_RESULT_ERROR_NO_SUCH_PARTITION;
	size = (u64)info.size * info.blksz;
	if (offset < 0)
		offset += size;
	if (offset < 0 || offset > size)
		return AVB_IO_RESULT_ERROR_RANGE_OUTSIDE_PARTITION;
	if (num_bytes > size - offset)
		num_bytes = size - offset;
	if (part_read(&info, offset, num_bytes, buffer))
		return AVB_IO_RESULT_ERROR_IO;
	*out_num_read = num_bytes;
	return AVB_IO_RESULT_OK;
}

/* The boot partition straight into the load buffer, so that what is booted
 * is what libavb hashed. */
static AvbIOResult get_preloaded_partition(AvbOps *ops, const char *name, size_t num_bytes, u8 **out_pointer,
					   size_t *out_num_bytes_preloaded)
{
	struct disk_partition info;
	ulong blocks;
	u8 *buf;

	*out_pointer = NULL;
	*out_num_bytes_preloaded = 0;
	if (strcmp(name, k.boot_part))
		return AVB_IO_RESULT_OK;
	if (part(name, &info))
		return AVB_IO_RESULT_ERROR_NO_SUCH_PARTITION;
	if (num_bytes > CONFIG_CMD_KARIO_BOOT_LOAD_SIZE)
		return AVB_IO_RESULT_ERROR_OOM;
	if (num_bytes > (u64)info.size * info.blksz)
		num_bytes = info.size * info.blksz;
	blocks = DIV_ROUND_UP(num_bytes, info.blksz);
	buf = map_sysmem(CONFIG_CMD_KARIO_BOOT_LOAD_ADDR, blocks * info.blksz);
	if (blk_dread(k.desc, info.start, blocks, buf) != blocks)
		return AVB_IO_RESULT_ERROR_IO;
	*out_pointer = buf;
	*out_num_bytes_preloaded = num_bytes;
	k.boot_loaded = num_bytes;
	return AVB_IO_RESULT_OK;
}

static AvbIOResult write_to_partition(AvbOps *ops, const char *name, int64_t offset, size_t num_bytes,
				      const void *buffer)
{
	return AVB_IO_RESULT_ERROR_IO;
}

static AvbIOResult validate_vbmeta_public_key(AvbOps *ops, const u8 *key, size_t key_len, const u8 *meta,
					      size_t meta_len, bool *out_is_trusted)
{
	*out_is_trusted = key_len == sizeof(kario_avb_key) && !memcmp(key, kario_avb_key, key_len);
	return AVB_IO_RESULT_OK;
}

static AvbIOResult read_rollback_index(AvbOps *ops, size_t location, u64 *out)
{
	if (location >= KBP_ROLLBACK_LOCATIONS)
		return AVB_IO_RESULT_ERROR_IO;
	*out = k.store.rollback[location];
	return AVB_IO_RESULT_OK;
}

static AvbIOResult write_rollback_index(AvbOps *ops, size_t location, u64 index)
{
	return AVB_IO_RESULT_ERROR_IO;
}

static AvbIOResult read_is_device_unlocked(AvbOps *ops, bool *out_is_unlocked)
{
	*out_is_unlocked = k.store.unlocked;
	return AVB_IO_RESULT_OK;
}

static AvbIOResult get_unique_guid_for_partition(AvbOps *ops, const char *name, char *guid, size_t size)
{
	struct disk_partition info;

	if (part(name, &info))
		return AVB_IO_RESULT_ERROR_NO_SUCH_PARTITION;
	if (strlcpy(guid, disk_partition_uuid(&info), size) >= size)
		return AVB_IO_RESULT_ERROR_INSUFFICIENT_SPACE;
	return AVB_IO_RESULT_OK;
}

static AvbIOResult get_size_of_partition(AvbOps *ops, const char *name, u64 *out)
{
	struct disk_partition info;

	if (part(name, &info))
		return AVB_IO_RESULT_ERROR_NO_SUCH_PARTITION;
	*out = (u64)info.size * info.blksz;
	return AVB_IO_RESULT_OK;
}

static AvbOps ops = {
	.read_from_partition = read_from_partition,
	.get_preloaded_partition = get_preloaded_partition,
	.write_to_partition = write_to_partition,
	.validate_vbmeta_public_key = validate_vbmeta_public_key,
	.read_rollback_index = read_rollback_index,
	.write_rollback_index = write_rollback_index,
	.read_is_device_unlocked = read_is_device_unlocked,
	.get_unique_guid_for_partition = get_unique_guid_for_partition,
	.get_size_of_partition = get_size_of_partition,
};

static void store_load(void)
{
	const u8 *p = map_sysmem(CONFIG_CMD_KARIO_BOOT_STORE_ADDR, KBP_STORE_SIZE);
	int whole = kbp_store_read(p, KBP_STORE_SIZE, &k.store);
	flash_info_t *bank = addr2info(CONFIG_CMD_KARIO_BOOT_STORE_ADDR);

	unmap_sysmem(p);
	if (bank)
		printf("kario_boot: store at 0x%x, in the flash bank at 0x%lx (%lu KiB)\n",
		       CONFIG_CMD_KARIO_BOOT_STORE_ADDR, bank->start[0], bank->size >> 10);
	else
		printf("kario_boot: store at 0x%x, in no flash bank\n", CONFIG_CMD_KARIO_BOOT_STORE_ADDR);
	printf("kario_boot: store: %s%s, rollback indexes %llu %llu %llu %llu\n",
	       whole ? "" : "no record (a new device's state), ", k.store.unlocked ? "unlocked" : "locked",
	       k.store.rollback[0], k.store.rollback[1], k.store.rollback[2], k.store.rollback[3]);
}

static int store_save(void)
{
	ulong a = CONFIG_CMD_KARIO_BOOT_STORE_ADDR, end = a + CONFIG_CMD_KARIO_BOOT_STORE_SECT - 1;
	char buf[KBP_STORE_SIZE];
	flash_info_t *bank = addr2info(a);
	const void *p;
	int rc;

	if (!bank || bank != addr2info(end)) {
		printf("kario_boot: the store 0x%lx-0x%lx is not in one flash bank", a, end);
		if (bank)
			printf(" (0x%lx, %lu KiB)", bank->start[0], bank->size >> 10);
		printf("\n");
		return -1;
	}
	kbp_store_write((u8 *)buf, sizeof(buf), &k.store);
	if (flash_sect_protect(0, a, end) || flash_sect_erase(a, end))
		return -1;
	rc = flash_write(buf, a, sizeof(buf));
	flash_sect_protect(1, a, end);
	if (rc) {
		flash_perror(rc);
		return -1;
	}
	p = map_sysmem(a, sizeof(buf));
	rc = memcmp(p, buf, sizeof(buf));
	unmap_sysmem(p);
	return rc ? -1 : 0;
}

static int abc_read(const struct disk_partition *misc, struct bootloader_control *abc)
{
	if (part_read(misc, ABC_OFFSET, sizeof(*abc), abc))
		return -1;
	return abc->magic == BOOT_CTRL_MAGIC &&
	       abc->crc32_le == crc32(0, (void *)abc, offsetof(struct bootloader_control, crc32_le)) ? 0 : -1;
}

/* As AOSP's boot control marks a slot unbootable (and ABL a slot that
 * fails verification). */
static int mark_unbootable(const struct disk_partition *misc, int slot)
{
	struct bootloader_control abc;

	if (abc_read(misc, &abc))
		return -1;
	abc.slot_info[slot].priority = 0;
	abc.slot_info[slot].tries_remaining = 0;
	abc.slot_info[slot].successful_boot = 0;
	abc.crc32_le = crc32(0, (void *)&abc, offsetof(struct bootloader_control, crc32_le));
	return part_write(misc, ABC_OFFSET, sizeof(abc), &abc);
}

static int other_bootable(const struct disk_partition *misc, int slot)
{
	struct bootloader_control abc;

	return !abc_read(misc, &abc) && abc.slot_info[!slot].tries_remaining && !abc.slot_info[!slot].verity_corrupted;
}

static void wait_s(unsigned int s)
{
	for (; s; s--) {
		printf("kario_boot: %u s\n", s);
		mdelay(1000);
	}
}

static int power_off(void)
{
	return run_command("poweroff", 0);
}

static int boot(const u8 *img, size_t len, const char *words)
{
	u32 kernel_size, ramdisk_size, page;
	ulong kernel = env_get_hex("kernel_addr_r", 0), fdt = env_get_hex("fdtcontroladdr", 0);
	char cmdline[512 + 1024 + 1], *args, cmd[96];
	size_t kernel_at, ramdisk_at, n;

	if (len < BOOT_HEADER || memcmp(img, BOOT_MAGIC, 8) || get_unaligned_le32(img + 40) != 0) {
		printf("kario_boot: not an Android boot image of header version 0\n");
		return -1;
	}
	kernel_size = get_unaligned_le32(img + 8);
	ramdisk_size = get_unaligned_le32(img + 16);
	page = get_unaligned_le32(img + 36);
	kernel_at = page;
	ramdisk_at = kernel_at + ALIGN((size_t)kernel_size, page);
	if (!page || (page & (page - 1)) || ramdisk_at < kernel_at || ramdisk_at + ramdisk_size > len ||
	    ramdisk_size > CONFIG_CMD_KARIO_BOOT_LOAD_SIZE || !kernel || !fdt) {
		printf("kario_boot: the boot image's parts do not fit\n");
		return -1;
	}
	/* The header's cmdline, then its extra_cmdline, which mkbootimg fills
	 * with what does not fit the first. */
	n = strnlen((const char *)img + 64, 512);
	memcpy(cmdline, img + 64, n);
	memcpy(cmdline + n, img + 608, strnlen((const char *)img + 608, 1024));
	cmdline[n + strnlen((const char *)img + 608, 1024)] = '\0';
	args = malloc(strlen(cmdline) + strlen(words) + 2);
	if (!args)
		return -1;
	sprintf(args, "%s%s%s", cmdline, *cmdline ? " " : "", words);
	env_set("bootargs", args);
	printf("kario_boot: command line: %s\n", args);
	free(args);
	memmove(map_sysmem(kernel, kernel_size), img + kernel_at, kernel_size);
	memmove(map_sysmem(CONFIG_CMD_KARIO_BOOT_RAMDISK_ADDR, ramdisk_size), img + ramdisk_at, ramdisk_size);
	snprintf(cmd, sizeof(cmd), "booti 0x%lx 0x%lx:0x%x 0x%lx", kernel, (ulong)CONFIG_CMD_KARIO_BOOT_RAMDISK_ADDR,
		 ramdisk_size, fdt);
	return run_command(cmd, 0);
}

static int do_kario_boot(struct cmd_tbl *cmdtp, int flag, int argc, char *const argv[])
{
	static const char *const requested[] = {"boot", NULL};
	ALLOC_CACHE_ALIGN_BUFFER(u8, misc_buf, MISC_READ);
	struct disk_partition misc;
	struct bootloader_control abc;
	struct kbp_device dev = {0};
	struct kbp_verdict verdict = {0};
	struct kbp_slot slot_state = {0};
	struct kbp_boot words = {0};
	struct kbp_state state;
	AvbSlotVerifyData *data = NULL;
	AvbSlotVerifyResult result;
	u8 digest[AVB_SHA256_DIGEST_SIZE];
	char suffix[3] = "_a", line[256];
	int slot, i, raised = 0, rescue_bcb, have_abc;
	const u8 *img = NULL;
	size_t img_len = 0;

	if (argc != 3)
		return CMD_RET_USAGE;
	memset(&k, 0, sizeof(k));
	k.desc = blk_get_dev(argv[1], hextoul(argv[2], NULL));
	if (!k.desc) {
		printf("kario_boot: no block device %s %s\n", argv[1], argv[2]);
		return CMD_RET_FAILURE;
	}
	if (part("misc", &misc) || part_read(&misc, 0, MISC_READ, misc_buf)) {
		printf("kario_boot: no misc partition\n");
		return CMD_RET_FAILURE;
	}

	store_load();
	if (IS_ENABLED(CONFIG_CMD_KARIO_FASTBOOT) && kario_fastboot_asked(&misc, misc_buf)) {
		kario_fastboot();
		if (part_read(&misc, 0, MISC_READ, misc_buf)) {
			printf("kario_boot: no misc partition\n");
			return CMD_RET_FAILURE;
		}
	}
	dev.unlocked = k.store.unlocked;
	dev.shipped = kbp_record_shipped(misc_buf + KBP_RECORD_OFFSET, KBP_RECORD_SIZE);
	rescue_bcb = kbp_rescue(KBP_REASON_NONE, (const char *)misc_buf, 0);
	if (rescue_bcb) {
		memset(misc_buf, 0, sizeof(((struct bootloader_message *)0)->command));
		if (part_write(&misc, 0, sizeof(((struct bootloader_message *)0)->command), misc_buf))
			printf("kario_boot: cannot clear the bootloader message\n");
	}

	/* The slots as the system left them, before this boot's try is
	 * counted; metadata that does not check out is made anew by
	 * ab_select_slot, every slot on trial. */
	have_abc = !abc_read(&misc, &abc);
	slot = ab_select_slot(k.desc, &misc, true);
	if (slot < 0 || slot > 1) {
		printf("kario_boot: no bootable slot: powering off in 30 s\n");
		wait_s(30);
		return power_off();
	}
	if (have_abc) {
		/* AOSP's boot control: bootable while tries remain, marked
		 * successful only while bootable. */
		slot_state.unbootable = !abc.slot_info[slot].tries_remaining || abc.slot_info[slot].verity_corrupted;
		slot_state.successful = abc.slot_info[slot].successful_boot && !slot_state.unbootable;
	}
	suffix[1] = BOOT_SLOT_NAME(slot);
	snprintf(k.boot_part, sizeof(k.boot_part), "boot%s", suffix);
	printf("kario_boot: slot %c (%s)\n", suffix[1], slot_state.successful ? "successful" : "on trial");

	result = avb_slot_verify(&ops, requested, suffix,
				 dev.unlocked ? AVB_SLOT_VERIFY_FLAGS_ALLOW_VERIFICATION_ERROR : AVB_SLOT_VERIFY_FLAGS_NONE,
				 AVB_HASHTREE_ERROR_MODE_RESTART_AND_INVALIDATE, &data);
	verdict.verified = result == AVB_SLOT_VERIFY_RESULT_OK;
	printf("kario_boot: slot %c: %s\n", suffix[1],
	       verdict.verified ? "verified" : avb_slot_verify_result_to_string(result));
	for (i = 0; data && i < data->num_loaded_partitions; i++)
		if (!strcmp(data->loaded_partitions[i].partition_name, "boot")) {
			img = data->loaded_partitions[i].data;
			img_len = data->loaded_partitions[i].data_size;
		}
	state = kbp_boot_state(&dev, &verdict);
	if (state.action == KBP_WARN_THEN_POWER_OFF || !img) {
		if (data)
			avb_slot_verify_data_free(data);
		if (mark_unbootable(&misc, slot))
			printf("kario_boot: cannot mark slot %c unbootable\n", suffix[1]);
		if (other_bootable(&misc, slot)) {
			printf("kario_boot: slot %c refused, marked unbootable: resetting into slot %c\n", suffix[1],
			       BOOT_SLOT_NAME(!slot));
			return run_command("reset", 0);
		}
		printf("kario_boot: slot %c refused, boot state red: no slot to boot, powering off in %u s\n",
		       suffix[1], state.wait_s);
		wait_s(state.wait_s);
		return power_off();
	}

	for (i = 0; i < KBP_ROLLBACK_LOCATIONS; i++) {
		u64 next = kbp_rollback_next(&dev, &verdict, &slot_state, k.store.rollback[i], data->rollback_indexes[i]);

		if (next != k.store.rollback[i]) {
			printf("kario_boot: rollback index %d: %llu -> %llu\n", i, k.store.rollback[i], next);
			k.store.rollback[i] = next;
			raised = 1;
		}
	}
	if (raised && store_save())
		printf("kario_boot: cannot write the store\n");
	if (!raised)
		printf("kario_boot: rollback indexes kept\n");

	avb_slot_verify_data_calculate_vbmeta_digest(data, AVB_DIGEST_TYPE_SHA256, digest);
	avb_slot_verify_data_free(data);
	words.slot = suffix[1];
	words.color = state.color;
	words.vbmeta_digest = digest;
	words.digest_len = sizeof(digest);
	words.shipped = dev.shipped;
	words.rescue = rescue_bcb;
	if (kbp_cmdline(line, sizeof(line), &words) < 0) {
		printf("kario_boot: no command line\n");
		return CMD_RET_FAILURE;
	}
	printf("kario_boot: boot state %s\n", kbp_color_word(state.color));
	if (state.action == KBP_WARN_THEN_BOOT) {
		printf("kario_boot: %s: booting in %u s\n",
		       dev.unlocked ? "the bootloader is unlocked, the system cannot be trusted" :
				      "the system is signed by the owner's key",
		       state.wait_s);
		wait_s(state.wait_s);
	}
	boot(img, img_len, line);
	return CMD_RET_FAILURE;
}

U_BOOT_CMD(kario_boot, 3, 0, do_kario_boot, "Kario's verified A/B boot",
	   "<interface> <dev> - boot the slot misc chooses, verified");

struct blk_desc *kario_disk(void)
{
	return k.desc;
}

int kario_part(const char *name, struct disk_partition *info)
{
	return part(name, info);
}

int kario_part_read(const struct disk_partition *info, u64 off, size_t n, void *out)
{
	return part_read(info, off, n, out);
}

int kario_part_write(const struct disk_partition *info, u64 off, size_t n, const void *in)
{
	return part_write(info, off, n, in);
}

int kario_abc_read(const struct disk_partition *misc, struct bootloader_control *abc)
{
	return abc_read(misc, abc);
}

struct kbp_store *kario_store(void)
{
	return &k.store;
}

int kario_store_save(void)
{
	return store_save();
}

void kario_wait(unsigned int s)
{
	wait_s(s);
}

int kario_boot_image(const u8 *img, size_t len, const char *words)
{
	return boot(img, len, words);
}
