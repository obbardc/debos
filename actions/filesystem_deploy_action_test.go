// Copyright (c) Qualcomm Technologies, Inc. and/or its subsidiaries.

package actions_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/go-debos/debos"
	"github.com/go-debos/debos/actions"
	"github.com/stretchr/testify/require"
)

func TestFilesystemDeployImageFilesystem(t *testing.T) {
	newContext := func(rootdir string) *debos.Context {
		return &debos.Context{
			CommonContext: &debos.CommonContext{Rootdir: rootdir, Origins: map[string]string{}},
			SectorSize:    512,
		}
	}
	newImages := func() *actions.ImageFilesystemAction {
		return &actions.ImageFilesystemAction{Images: []actions.FilesystemImage{
			{Name: "root", FS: "ext4", Size: "1GiB", Mountpoint: "/", Fsck: true, FSUUID: "3ed8a1d9-3a2c-4b5e-8a6f-2b0c2e7b4c11"},
			{Name: "ro", FS: "squashfs", Source: "/usr"},
		}}
	}

	rootdir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(rootdir, "etc", "kernel"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(rootdir, "etc", "kernel", "cmdline"), []byte("console=ttyS0\n"), 0o644))

	context := newContext(rootdir)
	deploy := actions.NewFilesystemDeployAction()
	deploy.AppendKernelCmdline = "quiet"
	images := newImages()

	// As for a recipe: Verify all actions, then run them in order
	require.NoError(t, deploy.Verify(context))
	require.NoError(t, images.Verify(context))
	require.NoError(t, deploy.Run(context))

	// The files are set up in the target filesystem, which stays in place
	require.Equal(t, rootdir, context.Rootdir)

	fstab, err := os.ReadFile(filepath.Join(rootdir, "etc", "fstab"))
	require.NoError(t, err)
	require.Equal(t, "UUID=3ed8a1d9-3a2c-4b5e-8a6f-2b0c2e7b4c11\t/\text4\tdefaults\t0\t1\n", string(fstab))

	cmdline, err := os.ReadFile(filepath.Join(rootdir, "etc", "kernel", "cmdline"))
	require.NoError(t, err)
	require.Equal(t, "console=ttyS0 root=UUID=3ed8a1d9-3a2c-4b5e-8a6f-2b0c2e7b4c11 quiet\n", string(cmdline))

	t.Run("after image-filesystem", func(t *testing.T) {
		context := newContext(t.TempDir())

		require.NoError(t, newImages().Verify(context))
		require.ErrorContains(t, actions.NewFilesystemDeployAction().Verify(context), "must come before image-filesystem")
	})

	t.Run("without image", func(t *testing.T) {
		context := newContext(t.TempDir())
		deploy := actions.NewFilesystemDeployAction()

		require.NoError(t, deploy.Verify(context))
		require.ErrorContains(t, deploy.Run(context), "missing image-partition or image-filesystem action")
	})
}
