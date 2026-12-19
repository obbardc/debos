// Copyright (c) Qualcomm Technologies, Inc. and/or its subsidiaries.

package actions

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/go-debos/debos"
	"github.com/stretchr/testify/require"
)

func TestImageFilesystemGenerateFSTab(t *testing.T) {
	images := []FilesystemImage{
		{Name: "data", FS: "btrfs", Mountpoint: "/var/lib/data", FSUUID: "713CA942-5DB4-41F8-A365-E8F1CA967D7A", Options: []string{"noatime"}},
		{Name: "unmounted", FS: "ext4", FSUUID: "05d13ca0-7ea3-48d2-9824-8c94263e5692"},
		{Name: "esp", FS: "fat32", Mountpoint: "/boot/efi", FSUUID: "1234abcd", Fsck: true},
		{Name: "root", FS: "ext4", Mountpoint: "/", FSUUID: "3ED8A1D9-3A2C-4B5E-8A6F-2B0C2E7B4C11", Fsck: true},
	}

	require.Equal(t, ""+
		"UUID=3ed8a1d9-3a2c-4b5e-8a6f-2b0c2e7b4c11\t/\text4\tdefaults\t0\t1\n"+
		"UUID=1234-ABCD\t/boot/efi\tvfat\tdefaults\t0\t2\n"+
		"UUID=713ca942-5db4-41f8-a365-e8f1ca967d7a\t/var/lib/data\tbtrfs\tdefaults,noatime\t0\t0\n",
		generateFSTab(images))
}

func TestImageFilesystemSetupMountpoints(t *testing.T) {
	rootdir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(rootdir, "etc", "kernel"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(rootdir, "etc", "fstab"), []byte("# UNCONFIGURED FSTAB\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(rootdir, "etc", "kernel", "cmdline"), []byte("quiet\n"), 0o644))

	context := &debos.Context{CommonContext: &debos.CommonContext{Rootdir: rootdir}}
	action := NewImageFilesystemAction()
	action.Images = []FilesystemImage{
		{Name: "root", FS: "ext4", Mountpoint: "/", Fsck: true},
		{Name: "esp", FS: "vfat", Mountpoint: "/boot/efi", Fsck: true},
		{Name: "ro", FS: "squashfs", Source: "/usr"},
	}
	require.NoError(t, action.setupMountpoints(context))

	// UUIDs are generated in the form mkfs takes them
	require.Regexp(t, `^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`, action.Images[0].FSUUID)
	require.Regexp(t, `^[0-9a-f]{8}$`, action.Images[1].FSUUID)
	require.Empty(t, action.Images[2].FSUUID)

	require.DirExists(t, filepath.Join(rootdir, "boot", "efi"))

	fstab, err := os.ReadFile(filepath.Join(rootdir, "etc", "fstab"))
	require.NoError(t, err)
	require.Equal(t, generateFSTab(action.Images), string(fstab))

	cmdline, err := os.ReadFile(filepath.Join(rootdir, "etc", "kernel", "cmdline"))
	require.NoError(t, err)
	require.Equal(t, "quiet root=UUID="+action.Images[0].FSUUID+"\n", string(cmdline))

	t.Run("disabled", func(t *testing.T) {
		rootdir := t.TempDir()
		context := &debos.Context{CommonContext: &debos.CommonContext{Rootdir: rootdir}}
		action := ImageFilesystemAction{Images: []FilesystemImage{{Name: "root", FS: "ext4", Mountpoint: "/"}}}

		require.NoError(t, action.setupMountpoints(context))
		require.NoFileExists(t, filepath.Join(rootdir, "etc", "fstab"))
		require.NoFileExists(t, filepath.Join(rootdir, "etc", "kernel", "cmdline"))
	})

	t.Run("no mountpoints", func(t *testing.T) {
		rootdir := t.TempDir()
		context := &debos.Context{CommonContext: &debos.CommonContext{Rootdir: rootdir}}
		action := NewImageFilesystemAction()
		action.Images = []FilesystemImage{{Name: "root", FS: "ext4"}}

		require.NoError(t, action.setupMountpoints(context))
		require.NoFileExists(t, filepath.Join(rootdir, "etc", "fstab"))
		require.NoFileExists(t, filepath.Join(rootdir, "etc", "kernel", "cmdline"))
	})
}

func TestImageFilesystemNestedMountpoints(t *testing.T) {
	images := []debos.FilesystemImage{
		{Name: "root", Mountpoint: "/"},
		{Name: "boot", Mountpoint: "/boot"},
		{Name: "esp", Mountpoint: "/boot/efi"},
		{Name: "bootx", Mountpoint: "/bootx"},
		{Name: "data", Mountpoint: "/srv/data"},
		{Name: "ro"},
	}

	tests := []struct {
		image    FilesystemImage
		expected []string
	}{
		{FilesystemImage{Name: "root", Source: "/"}, []string{"/boot", "/bootx", "/srv/data"}},
		{FilesystemImage{Name: "boot", Source: "/boot"}, []string{"/boot/efi"}},
		{FilesystemImage{Name: "esp", Source: "/boot/efi"}, nil},
		{FilesystemImage{Name: "ro", Source: "srv"}, []string{"/srv/data"}},
	}

	for _, tc := range tests {
		require.Equal(t, tc.expected, tc.image.nestedMountpoints(images), tc.image.Name)
	}
}

func TestImageFilesystemHideMountpoints(t *testing.T) {
	scratchdir := t.TempDir()
	rootdir := filepath.Join(scratchdir, "root")
	esp := filepath.Join(rootdir, "boot", "efi")
	require.NoError(t, os.MkdirAll(filepath.Join(esp, "EFI"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(esp, "EFI", "BOOTX64.EFI"), []byte("bootloader"), 0o644))
	require.NoError(t, os.Chmod(esp, 0o700))

	context := &debos.Context{CommonContext: &debos.CommonContext{Rootdir: rootdir, Scratchdir: scratchdir}}
	restore, err := hideMountpoints(context, []string{"/boot/efi", "/missing"})
	require.NoError(t, err)

	// The mountpoint is empty, with the same permissions
	entries, err := os.ReadDir(esp)
	require.NoError(t, err)
	require.Empty(t, entries)
	info, err := os.Stat(esp)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o700), info.Mode().Perm())

	require.NoError(t, restore())

	content, err := os.ReadFile(filepath.Join(esp, "EFI", "BOOTX64.EFI"))
	require.NoError(t, err)
	require.Equal(t, "bootloader", string(content))

	// Nothing is left behind in the scratch directory
	entries, err = os.ReadDir(scratchdir)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, "root", entries[0].Name())
}
