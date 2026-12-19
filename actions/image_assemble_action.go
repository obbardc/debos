// Copyright (c) Qualcomm Technologies, Inc. and/or its subsidiaries.

/*
ImageAssemble Action

This action creates a partitioned disk image from filesystem images created
by the image-filesystem action. The partition table is written exactly as
given, and each filesystem image is copied to the start of its partition.

The disk image is assembled on the host once the build has finished, so
post-processing run actions which come after this action can use it. The
image is a sparse file: only the parts of the filesystem images which contain
data are copied.

	# Yaml syntax:
	- action: image-assemble
	  imagename: image_name
	  imagesize: size
	  partitiontype: gpt
	  diskid: string
	  partitions:
	    <list of partitions>

Mandatory properties:

- imagename -- the name of the image file, relative to the artifact directory.

- partitiontype -- partition table type. Currently only 'gpt' and 'msdos'
partition tables are supported. For 'msdos', at most 4 primary partitions are
supported: extended and logical partitions are not supported yet.

- partitions -- list of partitions, at least one partition is needed.
Partitions are numbered in the order they are listed. Partition properties are
described below.

Optional properties:

- imagesize -- size of the disk image in human-readable form, e.g. 4GiB.
Defaults to the smallest size which fits all partitions and the partition
table, rounded up to a multiple of 1MiB.

- diskid -- disk unique identifier string, in the same format as for the
image-partition action.

	# Yaml syntax for the partitions list:
	  partitions:
	    - image: image name
	      start: offset
	      end: offset
	      partlabel: partition label
	      parttype: string
	      partuuid: string

Mandatory properties:

- start -- offset from the beginning of the disk where the partition starts,
in human-readable form (e.g. 1MiB) or in sectors with an 's' suffix (e.g.
2048s). Must be a multiple of the sector size.

Optional properties:

- image -- name of the image, as set in the image-filesystem action, to copy
into the partition. If not set, the partition is left empty and 'end' is
mandatory.

- end -- offset from the beginning of the disk where the partition ends, in
the same form as 'start'. The partition covers the range from 'start' up to,
but not including, 'end'. Defaults to the end of the image, rounded up to the
sector size. Setting it allows the partition to be larger than the image, e.g.
to grow the filesystem on first boot.

- partlabel -- label for the partition in the GPT partition table. Defaults to
the image name. May only be used for GPT partitions.

- parttype -- partition type, in the same format as for the image-partition
action, including the GPT partition type identifiers.

- partuuid -- GPT partition UUID string.

Unlike in the image-partition action, offsets can't be given as percentages of
the disk size, and the 'flags' and 'partattrs' properties of partitions are not
supported yet. They are refused rather than ignored.

	# Example: assemble the ESP and root filesystem images
	- action: image-assemble
	  imagename: disk.img
	  partitiontype: gpt
	  partitions:
	    - image: esp
	      parttype: esp
	      start: 1MiB
	    - image: root
	      parttype: root
	      start: 257MiB
	      end: 6GiB
*/
package actions

import (
	"cmp"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/go-debos/debos"
)

const (
	// Size of the GPT partition entry array: 128 entries of 128 bytes.
	gptEntriesSize = 128 * 128

	// lseek(2) whence values to find data and holes in sparse files.
	seekData = 3
	seekHole = 4
)

// AssemblePartition describes a partition of the image created by the
// image-assemble action.
type AssemblePartition struct {
	Image     string
	Start     string
	End       string
	PartLabel string
	PartType  string
	PartUUID  string

	// Refused until they are supported, so recipes written for
	// image-partition don't silently lose them
	Flags     []string
	PartAttrs []string

	source string // Path of the image relative to the artifact directory
	start  int64
	end    int64 // Zero if it depends on the size of the image
}

// ImageAssembleAction implements the image-assemble action.
type ImageAssembleAction struct {
	debos.BaseAction `yaml:",inline"`

	ImageName     string
	ImageSize     string
	PartitionType string
	DiskID        string
	Partitions    []AssemblePartition

	size int64
}

// parseOffset parses a human-readable size, or a number of sectors with an
// 's' suffix.
func parseOffset(offset string, sectorSize int64) (int64, error) {
	// TODO: support percentages of the disk size, as image-partition does
	// through parted. They need the disk size, which defaults to a size
	// computed from the partitions.
	if strings.HasSuffix(offset, "%") {
		return 0, fmt.Errorf("offset %s: percentages are not supported yet", offset)
	}

	if sectors, ok := strings.CutSuffix(offset, "s"); ok {
		n, err := strconv.ParseInt(sectors, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("failed to parse offset %s: %w", offset, err)
		}

		return n * sectorSize, nil
	}

	return parseSize(offset)
}

func roundUp(n, multiple int64) int64 {
	return (n + multiple - 1) / multiple * multiple
}

// tableSize returns the number of bytes the partition table needs at the
// start and at the end of the disk.
func (a *ImageAssembleAction) tableSize(sectorSize int64) (int64, int64) {
	if a.PartitionType == "msdos" {
		return sectorSize, 0
	}

	// Protective MBR, header and entries at the start, backup entries and
	// header at the end
	entries := roundUp(gptEntriesSize, sectorSize)

	return 2*sectorSize + entries, entries + sectorSize
}

func (p *AssemblePartition) verify(context *debos.Context, partitionType string, sectorSize int64) error {
	var err error

	// TODO: support flags and partattrs, e.g. with sfdisk's attrs= field
	// for GPT and the bootable field for msdos.
	if len(p.Flags) > 0 {
		return errors.New("partition flags are not supported yet")
	}
	if len(p.PartAttrs) > 0 {
		return errors.New("partition attributes are not supported yet")
	}

	if p.Start == "" {
		return errors.New("partition missing start")
	}
	p.start, err = parseOffset(p.Start, sectorSize)
	if err != nil {
		return err
	}

	if p.End != "" {
		p.end, err = parseOffset(p.End, sectorSize)
		if err != nil {
			return err
		}
		if p.end <= p.start {
			return fmt.Errorf("partition end %s must be after its start %s", p.End, p.Start)
		}
	}

	if p.start%sectorSize != 0 || p.end%sectorSize != 0 {
		return fmt.Errorf("partition start %s and end %s must be multiples of the sector size %d",
			p.Start, p.End, sectorSize)
	}

	if p.Image == "" {
		if p.End == "" {
			return errors.New("partition without an image must have an end")
		}
	} else {
		idx := slices.IndexFunc(context.FilesystemImages, func(img debos.FilesystemImage) bool {
			return img.Name == p.Image
		})
		if idx < 0 {
			return fmt.Errorf("image %s not found, it must be created by an earlier image-filesystem action", p.Image)
		}
		p.source = context.FilesystemImages[idx].Path
	}

	if p.PartLabel != "" && partitionType != "gpt" {
		return errors.New("can only set partition partlabel on GPT partition tables")
	}
	if p.PartLabel == "" && partitionType == "gpt" {
		p.PartLabel = p.Image
	}
	if strings.ContainsAny(p.PartLabel, "\"\n") {
		return fmt.Errorf("partition label %q must not contain quotes or newlines", p.PartLabel)
	}

	if p.PartUUID != "" {
		if partitionType != "gpt" {
			return fmt.Errorf("setting the partition UUID is not supported for %s", partitionType)
		}
		if _, err := debos.ParseGUID(p.PartUUID); err != nil {
			return fmt.Errorf("incorrect partition UUID %s: %w", p.PartUUID, err)
		}
	}

	if p.PartType != "" {
		switch partitionType {
		case "gpt":
			p.PartType, err = findPartTypeUUID(context, p.PartType)
			if err != nil {
				return fmt.Errorf("invalid GPT partition type: %w", err)
			}
		case "msdos":
			if _, err := hex.DecodeString(p.PartType); err != nil || len(p.PartType) != 2 {
				return fmt.Errorf("incorrect partition type %s, should be 2 hexadecimal characters", p.PartType)
			}
			// TODO: support extended and logical partitions, see the
			// partition count check in Verify.
			switch strings.ToLower(p.PartType) {
			case "05", "0f", "85":
				return fmt.Errorf("extended partition type %s is not supported yet", p.PartType)
			}
		}
	}

	return nil
}

// Verify checks the properties of the image-assemble action and the layout
// of the partitions, as far as the sizes of the images are known.
func (a *ImageAssembleAction) Verify(context *debos.Context) error {
	if a.ImageName == "" {
		return errors.New("imagename is a mandatory property")
	}
	if !filepath.IsLocal(a.ImageName) {
		return fmt.Errorf("imagename %s must be relative to the artifact directory", a.ImageName)
	}
	a.ImageName = filepath.Clean(a.ImageName)

	switch a.PartitionType {
	case "gpt":
		if a.DiskID != "" {
			if _, err := debos.ParseGUID(a.DiskID); err != nil {
				return fmt.Errorf("incorrect disk GUID %s: %w", a.DiskID, err)
			}
		}
	case "msdos":
		if a.DiskID != "" {
			if _, err := hex.DecodeString(a.DiskID); err != nil || len(a.DiskID) != 8 {
				return fmt.Errorf("incorrect disk ID %s, should be 32-bit hexadecimal number", a.DiskID)
			}
			a.DiskID = "0x" + a.DiskID
		}
		// TODO: support more partitions through an extended partition
		// holding logical ones. Unlike image-partition, the extended
		// partition should be given in the recipe rather than added
		// implicitly, so the layout stays exactly as written.
		if len(a.Partitions) > 4 {
			return errors.New("at most 4 partitions are supported for msdos partition tables, " +
				"extended and logical partitions are not supported yet")
		}
	default:
		return fmt.Errorf("only GPT and MSDOS partition types are supported, not %s", a.PartitionType)
	}

	if len(a.Partitions) == 0 {
		return errors.New("at least one partition is needed")
	}

	sectorSize := int64(context.SectorSize)
	sizes := make([]int64, len(a.Partitions))
	for idx := range a.Partitions {
		p := &a.Partitions[idx]
		if err := p.verify(context, a.PartitionType, sectorSize); err != nil {
			return fmt.Errorf("partition %d: %w", idx+1, err)
		}

		if p.source == a.ImageName {
			return fmt.Errorf("imagename %s would overwrite image %s", a.ImageName, p.Image)
		}

		// Read-only images are sized to fit their contents, so their
		// size isn't known until they are created
		sizes[idx] = -1
		for _, img := range context.FilesystemImages {
			if img.Name == p.Image && img.Size > 0 {
				sizes[idx] = img.Size
			}
		}
	}

	if a.ImageSize != "" {
		size, err := parseSize(a.ImageSize)
		if err != nil {
			return fmt.Errorf("failed to parse image size %s: %w", a.ImageSize, err)
		}
		if size%sectorSize != 0 {
			return fmt.Errorf("image size %s must be a multiple of the sector size %d", a.ImageSize, sectorSize)
		}
		a.size = size
	}

	_, _, err := a.layout(sectorSize, sizes)

	return err
}

// layout checks that the partitions fit in the disk without overlapping, and
// returns the end of each partition and the size of the disk. sizes holds the
// size of each partition's image, or a negative value if it isn't known yet;
// partitions whose end depends on an unknown size are skipped.
func (a *ImageAssembleAction) layout(sectorSize int64, sizes []int64) ([]int64, int64, error) {
	head, tail := a.tableSize(sectorSize)
	ends := make([]int64, len(a.Partitions))
	var known []int

	for idx, p := range a.Partitions {
		if p.start < head {
			return nil, 0, fmt.Errorf("partition %d starts at %d, before the end of the partition table at %d",
				idx+1, p.start, head)
		}

		ends[idx] = p.end
		if p.source != "" && sizes[idx] >= 0 {
			minEnd := p.start + roundUp(sizes[idx], sectorSize)
			if ends[idx] == 0 {
				ends[idx] = minEnd
			} else if ends[idx] < minEnd {
				return nil, 0, fmt.Errorf("partition %d is too small for image %s of %d bytes",
					idx+1, p.Image, sizes[idx])
			}
		}

		if ends[idx] == 0 {
			continue
		}

		if a.PartitionType == "msdos" && (p.start/sectorSize > 0xffffffff || (ends[idx]-p.start)/sectorSize > 0xffffffff) {
			return nil, 0, fmt.Errorf("partition %d doesn't fit in an msdos partition table", idx+1)
		}

		known = append(known, idx)
	}

	slices.SortFunc(known, func(x, y int) int {
		return cmp.Compare(a.Partitions[x].start, a.Partitions[y].start)
	})
	var lastEnd int64
	for i, idx := range known {
		if i > 0 && a.Partitions[idx].start < ends[known[i-1]] {
			return nil, 0, fmt.Errorf("partition %d overlaps partition %d", idx+1, known[i-1]+1)
		}
		lastEnd = max(lastEnd, ends[idx])
	}

	size := a.size
	if size == 0 {
		size = roundUp(lastEnd+tail, 1024*1024)
	} else if lastEnd > size-tail {
		return nil, 0, fmt.Errorf("partitions end at %d, beyond the end of the image at %d", lastEnd, size-tail)
	}

	return ends, size, nil
}

func (a *ImageAssembleAction) partitionTable(sectorSize int64, ends []int64) string {
	var script strings.Builder

	if a.PartitionType == "gpt" {
		head, _ := a.tableSize(sectorSize)
		script.WriteString("label: gpt\n")
		// Allow partitions right after the partition table
		fmt.Fprintf(&script, "first-lba: %d\n", head/sectorSize)
	} else {
		script.WriteString("label: dos\n")
	}
	if a.DiskID != "" {
		fmt.Fprintf(&script, "label-id: %s\n", a.DiskID)
	}
	script.WriteString("\n")

	for idx, p := range a.Partitions {
		fields := []string{
			fmt.Sprintf("start=%d", p.start/sectorSize),
			fmt.Sprintf("size=%d", (ends[idx]-p.start)/sectorSize),
		}
		if p.PartType != "" {
			fields = append(fields, "type="+p.PartType)
		}
		if p.PartUUID != "" {
			fields = append(fields, "uuid="+p.PartUUID)
		}
		if p.PartLabel != "" {
			fields = append(fields, `name="`+p.PartLabel+`"`)
		}
		script.WriteString(strings.Join(fields, ", ") + "\n")
	}

	return script.String()
}

// copyData copies the parts of src which contain data to dst at offset,
// leaving holes in dst where src has holes.
func copyData(dst *os.File, offset int64, src *os.File, size int64) error {
	for pos := int64(0); pos < size; {
		data, err := src.Seek(pos, seekData)
		if errors.Is(err, syscall.ENXIO) {
			// Only a hole is left
			return nil
		}
		if err != nil {
			return fmt.Errorf("failed to find data in %s: %w", src.Name(), err)
		}

		hole, err := src.Seek(data, seekHole)
		if err != nil {
			return fmt.Errorf("failed to find hole in %s: %w", src.Name(), err)
		}

		if _, err := src.Seek(data, io.SeekStart); err != nil {
			return fmt.Errorf("failed to seek in %s: %w", src.Name(), err)
		}
		if _, err := dst.Seek(offset+data, io.SeekStart); err != nil {
			return fmt.Errorf("failed to seek in %s: %w", dst.Name(), err)
		}

		// Copying from an *os.File lets the kernel copy the data, or even
		// share it on filesystems which support reflinks
		n, err := dst.ReadFrom(io.LimitReader(src, hole-data))
		if err != nil {
			return fmt.Errorf("failed to copy %s: %w", src.Name(), err)
		}
		if n != hole-data {
			return fmt.Errorf("short copy of %s, got %d of %d bytes", src.Name(), n, hole-data)
		}

		pos = hole
	}

	return nil
}

func (a *ImageAssembleAction) writePartitionTable(image string, sectorSize int64, ends []int64) error {
	args := []string{"--no-reread", "--no-tell-kernel"}
	if sectorSize != 512 {
		args = append(args, "--sector-size", strconv.FormatInt(sectorSize, 10))
	}
	args = append(args, image)

	cmd := exec.Command("sfdisk", args...)
	cmd.Stdin = strings.NewReader(a.partitionTable(sectorSize, ends))
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("failed to write partition table: %w\n%s", err, out)
	}

	return nil
}

func (a *ImageAssembleAction) copyImages(context *debos.Context, image string, sizes []int64) error {
	disk, err := os.OpenFile(image, os.O_WRONLY, 0)
	if err != nil {
		return fmt.Errorf("failed to open image: %w", err)
	}

	for idx, p := range a.Partitions {
		if p.source == "" {
			continue
		}

		src, err := os.Open(path.Join(context.Artifactdir, p.source))
		if err != nil {
			return errors.Join(fmt.Errorf("failed to open image %s: %w", p.Image, err), disk.Close())
		}

		err = copyData(disk, p.start, src, sizes[idx])
		err = errors.Join(err, src.Close())
		if err != nil {
			return errors.Join(err, disk.Close())
		}
	}

	if err := disk.Sync(); err != nil {
		return errors.Join(fmt.Errorf("failed to sync image: %w", err), disk.Close())
	}

	if err := disk.Close(); err != nil {
		return fmt.Errorf("failed to close image: %w", err)
	}

	return nil
}

// PostMachine assembles the disk image on the host after the filesystem
// images have been created.
func (a *ImageAssembleAction) PostMachine(context *debos.Context) error {
	sectorSize := int64(context.SectorSize)

	sizes := make([]int64, len(a.Partitions))
	for idx, p := range a.Partitions {
		if p.source == "" {
			continue
		}

		info, err := os.Stat(path.Join(context.Artifactdir, p.source))
		if err != nil {
			return fmt.Errorf("failed to find image %s: %w", p.Image, err)
		}
		sizes[idx] = info.Size()
	}

	ends, size, err := a.layout(sectorSize, sizes)
	if err != nil {
		return err
	}

	image := path.Join(context.Artifactdir, a.ImageName)
	img, err := os.OpenFile(image, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o666)
	if err != nil {
		return fmt.Errorf("failed to create image: %w", err)
	}
	if err := img.Truncate(size); err != nil {
		return errors.Join(fmt.Errorf("failed to resize image: %w", err), img.Close())
	}
	if err := img.Close(); err != nil {
		return fmt.Errorf("failed to close image: %w", err)
	}

	if err := a.writePartitionTable(image, sectorSize, ends); err != nil {
		return err
	}

	return a.copyImages(context, image, sizes)
}

// PostMachineCleanup removes the image in case of any action failure.
func (a *ImageAssembleAction) PostMachineCleanup(context *debos.Context) error {
	if context.State == debos.Success || a.ImageName == "" {
		return nil
	}

	image := path.Join(context.Artifactdir, a.ImageName)
	if err := os.Remove(image); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("failed to remove image %s: %w", image, err)
	}

	return nil
}
