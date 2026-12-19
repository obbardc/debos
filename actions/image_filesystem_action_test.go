// Copyright (c) Qualcomm Technologies, Inc. and/or its subsidiaries.

package actions_test

import (
	"testing"

	"github.com/go-debos/debos"
	"github.com/go-debos/debos/actions"
	"github.com/stretchr/testify/require"
)

func TestImageFilesystemVerify(t *testing.T) {
	tests := []struct {
		name  string
		image actions.FilesystemImage
		err   string
	}{
		{name: "ext4", image: actions.FilesystemImage{Name: "root", FS: "ext4", Size: "1GiB"}},
		{name: "squashfs", image: actions.FilesystemImage{Name: "ro", FS: "squashfs"}},
		{name: "missing size", image: actions.FilesystemImage{Name: "root", FS: "ext4"}, err: "missing size"},
		{name: "size on read-only fs", image: actions.FilesystemImage{Name: "ro", FS: "erofs", Size: "1GiB"}, err: "size is not supported"},
		{name: "unsupported fs", image: actions.FilesystemImage{Name: "x", FS: "ntfs", Size: "1GiB"}, err: "unsupported filesystem"},
		{name: "label too long", image: actions.FilesystemImage{Name: "efi-system-part", FS: "vfat", Size: "64MiB"}, err: "too long"},
		{name: "absolute destination", image: actions.FilesystemImage{Name: "root", FS: "ext4", Size: "1GiB", Destination: "/tmp/root.img"}, err: "relative"},
		{name: "squashfs label", image: actions.FilesystemImage{Name: "ro", FS: "squashfs", FSLabel: "ro"}, err: "fslabel is not supported"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			context := &debos.Context{CommonContext: &debos.CommonContext{}, SectorSize: 512}
			action := actions.ImageFilesystemAction{Images: []actions.FilesystemImage{tc.image}}

			err := action.Verify(context)
			if tc.err == "" {
				require.NoError(t, err)
				require.Len(t, context.FilesystemImages, 1)
			} else {
				require.ErrorContains(t, err, tc.err)
			}
		})
	}

	t.Run("duplicate names across actions", func(t *testing.T) {
		context := &debos.Context{CommonContext: &debos.CommonContext{}, SectorSize: 512}
		first := actions.ImageFilesystemAction{Images: []actions.FilesystemImage{{Name: "root", FS: "ext4", Size: "1GiB"}}}
		second := actions.ImageFilesystemAction{Images: []actions.FilesystemImage{{Name: "root", FS: "btrfs", Size: "1GiB", Destination: "other.img"}}}

		require.NoError(t, first.Verify(context))
		require.ErrorContains(t, second.Verify(context), "image root already exists")
	})
}
