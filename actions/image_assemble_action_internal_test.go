// Copyright (c) Qualcomm Technologies, Inc. and/or its subsidiaries.

package actions

import (
	"bytes"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/go-debos/debos"
	"github.com/stretchr/testify/require"
)

func TestImageAssemblePartitionTable(t *testing.T) {
	context := &debos.Context{
		CommonContext: &debos.CommonContext{
			FilesystemImages: []debos.FilesystemImage{
				{Name: "esp", Path: "esp.img", Size: 64 * 1024 * 1024},
				{Name: "root", Path: "rootfs.img", Size: 256 * 1024 * 1024},
			},
		},
		Architecture: "arm64",
		SectorSize:   4096,
	}

	action := ImageAssembleAction{
		ImageName:     "disk.img",
		PartitionType: "gpt",
		DiskID:        "12345678-1234-1234-1234-123456789012",
		Partitions: []AssemblePartition{
			{Image: "esp", Start: "1MiB", PartType: "esp", PartLabel: "ESP"},
			{Image: "root", Start: "65MiB", End: "512MiB", PartType: "root", PartUUID: "87654321-1234-5678-9012-345678901234"},
		},
	}
	require.NoError(t, action.Verify(context))

	ends, size, err := action.layout(4096, []int64{64 * 1024 * 1024, 256 * 1024 * 1024})
	require.NoError(t, err)
	require.Equal(t, int64(513*1024*1024), size)

	require.Equal(t, `label: gpt
first-lba: 6
label-id: 12345678-1234-1234-1234-123456789012

start=256, size=16384, type=c12a7328-f81f-11d2-ba4b-00a0c93ec93b, name="ESP"
start=16640, size=114432, type=b921b045-1df0-41c3-af44-4c6f280d3fae, uuid=87654321-1234-5678-9012-345678901234, name="root"
`, action.partitionTable(4096, ends))
}

func TestCopyDataKeepsHoles(t *testing.T) {
	dir := t.TempDir()
	const mib = 1024 * 1024

	// Source: 4MiB with data in the first and third MiB only
	srcPath := filepath.Join(dir, "src.img")
	data := bytes.Repeat([]byte{0xaa}, mib)
	src, err := os.Create(srcPath)
	require.NoError(t, err)
	require.NoError(t, src.Truncate(4*mib))
	_, err = src.WriteAt(data, 0)
	require.NoError(t, err)
	_, err = src.WriteAt(data, 2*mib)
	require.NoError(t, err)
	require.NoError(t, src.Close())

	dstPath := filepath.Join(dir, "dst.img")
	dst, err := os.Create(dstPath)
	require.NoError(t, err)
	require.NoError(t, dst.Truncate(8*mib))

	src, err = os.Open(srcPath)
	require.NoError(t, err)
	require.NoError(t, copyData(dst, mib, src, 4*mib))
	require.NoError(t, src.Close())
	require.NoError(t, dst.Close())

	out, err := os.ReadFile(dstPath)
	require.NoError(t, err)
	zero := make([]byte, mib)
	require.Equal(t, zero, out[0:mib])
	require.Equal(t, data, out[mib:2*mib])
	require.Equal(t, zero, out[2*mib:3*mib])
	require.Equal(t, data, out[3*mib:4*mib])
	require.Equal(t, make([]byte, 4*mib), out[4*mib:])

	// Only the 2MiB of data should be allocated, unless the filesystem
	// doesn't support holes at all
	var st syscall.Stat_t
	require.NoError(t, syscall.Stat(dstPath, &st))
	require.LessOrEqual(t, st.Blocks*512, int64(4*mib))
}
