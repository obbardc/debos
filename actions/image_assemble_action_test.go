// Copyright (c) Qualcomm Technologies, Inc. and/or its subsidiaries.

package actions_test

import (
	"testing"

	"github.com/go-debos/debos"
	"github.com/go-debos/debos/actions"
	"github.com/stretchr/testify/require"
)

func assembleContext(sectorSize int) *debos.Context {
	return &debos.Context{
		CommonContext: &debos.CommonContext{
			FilesystemImages: []debos.FilesystemImage{
				{Name: "esp", Path: "esp.img", Size: 64 * 1024 * 1024},
				{Name: "root", Path: "rootfs.img", Size: 256 * 1024 * 1024},
				{Name: "ro", Path: "ro.img"},
			},
		},
		Architecture: "amd64",
		SectorSize:   sectorSize,
	}
}

func TestImageAssembleVerify(t *testing.T) {
	gpt := func(parts ...actions.AssemblePartition) actions.ImageAssembleAction {
		return actions.ImageAssembleAction{ImageName: "disk.img", PartitionType: "gpt", Partitions: parts}
	}

	tests := []struct {
		name       string
		action     actions.ImageAssembleAction
		sectorSize int
		err        string
	}{
		{
			name: "valid layout",
			action: gpt(
				actions.AssemblePartition{Image: "esp", Start: "1MiB", PartType: "esp"},
				actions.AssemblePartition{Image: "root", Start: "65MiB", End: "1GiB", PartType: "root"},
				actions.AssemblePartition{Image: "ro", Start: "1GiB"},
				actions.AssemblePartition{Start: "34s", End: "2048s"},
			),
		},
		{
			name: "4096 byte sectors",
			action: gpt(
				actions.AssemblePartition{Image: "esp", Start: "24KiB"},
			),
			sectorSize: 4096,
		},
		{
			name:   "unknown image",
			action: gpt(actions.AssemblePartition{Image: "missing", Start: "1MiB"}),
			err:    "image missing not found",
		},
		{
			name:   "empty partition without end",
			action: gpt(actions.AssemblePartition{Start: "1MiB"}),
			err:    "must have an end",
		},
		{
			name:   "start inside the partition table",
			action: gpt(actions.AssemblePartition{Image: "esp", Start: "16KiB"}),
			err:    "before the end of the partition table",
		},
		{
			name:   "unaligned start",
			action: gpt(actions.AssemblePartition{Image: "esp", Start: "1MB"}),
			err:    "multiples of the sector size",
		},
		{
			name:   "partition smaller than image",
			action: gpt(actions.AssemblePartition{Image: "esp", Start: "1MiB", End: "33MiB"}),
			err:    "too small for image esp",
		},
		{
			name: "overlapping partitions",
			action: gpt(
				actions.AssemblePartition{Image: "esp", Start: "1MiB"},
				actions.AssemblePartition{Image: "root", Start: "64MiB"},
			),
			err: "partition 2 overlaps partition 1",
		},
		{
			name: "image too small",
			action: actions.ImageAssembleAction{
				ImageName: "disk.img", ImageSize: "65MiB", PartitionType: "gpt",
				Partitions: []actions.AssemblePartition{{Image: "esp", Start: "1MiB"}},
			},
			err: "beyond the end of the image",
		},
		{
			name: "msdos partlabel",
			action: actions.ImageAssembleAction{
				ImageName: "disk.img", PartitionType: "msdos",
				Partitions: []actions.AssemblePartition{{Image: "esp", Start: "1MiB", PartLabel: "ESP"}},
			},
			err: "partlabel on GPT",
		},
		{
			name: "msdos with more than 4 partitions",
			action: actions.ImageAssembleAction{
				ImageName: "disk.img", PartitionType: "msdos",
				Partitions: make([]actions.AssemblePartition, 5),
			},
			err: "at most 4 partitions",
		},
		{
			name:   "percentage start",
			action: gpt(actions.AssemblePartition{Image: "esp", Start: "0%"}),
			err:    "percentages are not supported yet",
		},
		{
			name:   "percentage end",
			action: gpt(actions.AssemblePartition{Image: "root", Start: "65MiB", End: "100%"}),
			err:    "percentages are not supported yet",
		},
		{
			name:   "flags",
			action: gpt(actions.AssemblePartition{Image: "esp", Start: "1MiB", Flags: []string{"boot"}}),
			err:    "partition flags are not supported yet",
		},
		{
			name:   "partattrs",
			action: gpt(actions.AssemblePartition{Image: "esp", Start: "1MiB", PartAttrs: []string{"2"}}),
			err:    "partition attributes are not supported yet",
		},
		{
			name: "msdos extended partition",
			action: actions.ImageAssembleAction{
				ImageName: "disk.img", PartitionType: "msdos",
				Partitions: []actions.AssemblePartition{{Start: "1MiB", End: "2MiB", PartType: "0F"}},
			},
			err: "extended partition type 0F is not supported yet",
		},
		{
			name:   "image overwrites a filesystem image",
			action: actions.ImageAssembleAction{ImageName: "esp.img", PartitionType: "gpt", Partitions: []actions.AssemblePartition{{Image: "esp", Start: "1MiB"}}},
			err:    "would overwrite image esp",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			sectorSize := tc.sectorSize
			if sectorSize == 0 {
				sectorSize = 512
			}

			err := tc.action.Verify(assembleContext(sectorSize))
			if tc.err == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.err)
			}
		})
	}
}
