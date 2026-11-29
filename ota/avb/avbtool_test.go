package avb

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// The vendored avbtool, which the build signs the vbmeta images with.
const avbtool = "../../yocto/meta-phone/recipes-devtools/avbtool/files/avbtool.py"

func run(t *testing.T, name string, args ...string) []byte {
	t.Helper()
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v: %v\n%s", name, args, err, out)
	}
	return out
}

// avbtool's images as phone-avb.bbclass makes them: the root's hashtree
// descriptor from a footer on a copy of the slot's data, with the salt of
// its verity descriptor; the boot image's from its hash footer; the vbmeta
// image with both, signed SHA256_RSA4096.
func TestAvbtoolImages(t *testing.T) {
	for _, tool := range []string{"python3", "openssl"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip("no " + tool)
		}
	}
	dir := t.TempDir()
	at := func(n string) string { return filepath.Join(dir, n) }
	run(t, "openssl", "genrsa", "-out", at("avb.key.pem"), "4096")
	run(t, "openssl", "rsa", "-in", at("avb.key.pem"), "-pubout", "-out", at("avb.pub.pem"))

	data, d := slot(t, 300)
	_ = os.WriteFile(at("rootfs.data"), data, 0o644)
	run(t, "python3", avbtool, "add_hashtree_footer", "--image", at("rootfs.data"), "--partition_name", "rootfs",
		"--hash_algorithm", "sha256", "--block_size", "4096", "--salt", hex.EncodeToString(d.Salt), "--do_not_generate_fec",
		"--do_not_append_vbmeta_image", "--output_vbmeta_image", at("rootfs.vbmeta"))
	boot := make([]byte, 123457)
	_, _ = rand.Read(boot)
	_ = os.WriteFile(at("boot.img"), boot, 0o644)
	run(t, "python3", avbtool, "add_hash_footer", "--image", at("boot.img"), "--partition_name", "boot",
		"--hash_algorithm", "sha256", "--dynamic_partition_size")
	run(t, "python3", avbtool, "make_vbmeta_image", "--output", at("vbmeta.img"), "--key", at("avb.key.pem"),
		"--algorithm", "SHA256_RSA4096", "--rollback_index", "7002", "--padding_size", "4096",
		"--include_descriptors_from_image", at("boot.img"), "--include_descriptors_from_image", at("rootfs.vbmeta"))
	run(t, "python3", avbtool, "extract_public_key", "--key", at("avb.pub.pem"), "--output", at("avb.pub.bin"))

	pemKey, _ := os.ReadFile(at("avb.pub.pem"))
	key, err := ReadPublicKey(pemKey)
	if err != nil {
		t.Fatal(err)
	}
	if bin, _ := os.ReadFile(at("avb.pub.bin")); !bytes.Equal(key, bin) {
		t.Fatal("the key's AVB encoding is not avbtool extract_public_key's")
	}
	b, _ := os.ReadFile(at("vbmeta.img"))
	v, err := Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	if err := v.Verify(key); err != nil {
		t.Fatal(err)
	}
	if v.Algorithm != 2 || v.RollbackIndex != 7002 {
		t.Errorf("algorithm %d, rollback index %d", v.Algorithm, v.RollbackIndex)
	}
	tree, err := v.Hashtree("rootfs")
	if err != nil {
		t.Fatal(err)
	}
	got, err := tree.Verity()
	if err != nil {
		t.Fatal(err)
	}
	// avbtool's tree is the one dm-verity's format 1 makes (package verity).
	if !got.Equal(d) {
		t.Errorf("avbtool's hashtree descriptor %s, the slot's verity descriptor %s", got.Marshal(), d.Marshal())
	}
	h, ok := v.Hash("boot")
	if !ok || h.ImageSize != uint64(len(boot)) {
		t.Fatalf("boot's hash descriptor: %+v", h)
	}
	if err := h.Check(bytes.NewReader(boot)); err != nil {
		t.Error(err)
	}
	aux := HeaderSize + int(be64(b, 12))
	for _, at := range []int{150, HeaderSize + 40, aux + 200} {
		x := append([]byte(nil), b...)
		x[at] ^= 1
		if v, err := Parse(x); err == nil && v.Verify(key) == nil {
			t.Errorf("avbtool's image with byte %d changed verified", at)
		}
	}
}
