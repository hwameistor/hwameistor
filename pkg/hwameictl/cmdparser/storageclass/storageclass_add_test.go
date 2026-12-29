package storageclass

import "testing"

func TestStorageClassAddFlagDefaults(t *testing.T) {
	if volumeKind != "LVM" {
		t.Errorf("volumeKind = %q, want %q", volumeKind, "LVM")
	}
	if diskType != "HDD" {
		t.Errorf("diskType = %q, want %q", diskType, "HDD")
	}
}

func TestStorageClassAddDiskTypeFlag(t *testing.T) {
	oldVolumeKind, oldDiskType := volumeKind, diskType
	t.Cleanup(func() { volumeKind, diskType = oldVolumeKind, oldDiskType })

	if err := storageClassAdd.ParseFlags([]string{"--diskType=SSD"}); err != nil {
		t.Fatal(err)
	}
	if diskType != "SSD" {
		t.Errorf("diskType = %q, want %q", diskType, "SSD")
	}
	if volumeKind != "LVM" {
		t.Errorf("volumeKind = %q, want %q", volumeKind, "LVM")
	}
}
