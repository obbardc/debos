// Copyright (c) Qualcomm Technologies, Inc. and/or its subsidiaries.

/*
ImageFilesystem Action

This action creates filesystem images from directories of the target
filesystem. The images are created directly as sparse files in the artifact
directory and filled by the mkfs tools, so no disk image, loop devices or
mounts are needed. The images can be used as they are, e.g. in update
bundles, or put together into a disk image by the image-assemble action.

Ownership, permissions, special files and extended attributes of the files
are kept on filesystems which support them. The filesystems are created for
disks with the sector size of the recipe.

	# Yaml syntax:
	- action: image-filesystem
	  images:
	    <list of images>

Mandatory properties:

- images -- list of filesystem images to create, at least one is needed.
Image properties are described below.

	# Yaml syntax for the images list:
	  images:
	    - name: image name
	      destination: filename
	      fs: filesystem
	      size: size
	      source: directory
	      fslabel: filesystem label
	      fsuuid: string
	      mkfsoptions: list of extra mkfs arguments

Mandatory properties:

- name -- name of the image, used to refer to it from the image-assemble
action. Must be unique.

- fs -- filesystem type of the image. Supported types are 'ext2', 'ext3',
'ext4', 'btrfs', 'vfat' (also 'fat12', 'fat16' and 'fat32'), and the read-only
types 'erofs' and 'squashfs'.

- size -- size of the image in human-readable form, e.g. 512MiB or 4GB,
including the filesystem's own overhead. The files must fit in the image.
Mandatory for writable filesystems. Not allowed for read-only filesystems,
which are sized to fit their contents.

Optional properties:

- destination -- name of the image file, relative to the artifact directory.
Defaults to the image name with the suffix ".img".

- source -- directory in the target filesystem to fill the image from.
Defaults to '/'. Files under directories which are put into other images,
e.g. /boot/efi, are not excluded.

- fslabel -- label for the filesystem. Defaults to the name of the image. Not
supported for 'squashfs'.

- fsuuid -- filesystem UUID string. Supported for 'ext2', 'ext3', 'ext4',
'btrfs' and 'erofs' in GUID format, and for 'vfat' as a 32-bit hexadecimal
number.

- mkfsoptions -- list of additional arguments passed as-is to the mkfs
command, after the arguments debos sets itself.

	# Example: ESP and root filesystem images
	- action: image-filesystem
	  images:
	    - name: esp
	      fs: vfat
	      size: 256MiB
	      source: /boot/efi
	    - name: root
	      destination: rootfs.img
	      fs: ext4
	      size: 4GiB
*/
package actions

import (
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strconv"

	"github.com/go-debos/debos"
)

// FilesystemImage describes an image created by the image-filesystem action.
type FilesystemImage struct {
	Name        string
	Destination string
	FS          string
	Size        string
	Source      string
	FSLabel     string
	FSUUID      string
	MkfsOptions []string

	size int64
}

// ImageFilesystemAction implements the image-filesystem action.
type ImageFilesystemAction struct {
	debos.BaseAction `yaml:",inline"`

	Images []FilesystemImage
}

func isFatFS(fs string) bool {
	switch fs {
	case "fat", "fat12", "fat16", "fat32", "msdos", "vfat":
		return true
	}

	return false
}

func isReadOnlyFS(fs string) bool {
	return fs == "erofs" || fs == "squashfs"
}

func (img *FilesystemImage) verify(context *debos.Context) error {
	if img.Name == "" {
		return errors.New("image without a name")
	}

	for _, other := range context.FilesystemImages {
		if other.Name == img.Name {
			return fmt.Errorf("image %s already exists", img.Name)
		}
	}

	if img.Destination == "" {
		img.Destination = img.Name + ".img"
	}
	if !filepath.IsLocal(img.Destination) {
		return fmt.Errorf("destination %s must be relative to the artifact directory", img.Destination)
	}
	img.Destination = filepath.Clean(img.Destination)

	for _, other := range context.FilesystemImages {
		if other.Path == img.Destination {
			return fmt.Errorf("destination %s is used by multiple images", img.Destination)
		}
	}

	if img.Source == "" {
		img.Source = "/"
	}

	var maxLabel int
	switch {
	case img.FS == "ext2", img.FS == "ext3", img.FS == "ext4":
		maxLabel = 16
	case img.FS == "btrfs":
		maxLabel = 255
	case img.FS == "erofs":
		maxLabel = 15
	case isFatFS(img.FS):
		maxLabel = 11
	case img.FS == "squashfs":
		if img.FSLabel != "" {
			return fmt.Errorf("fslabel is not supported for filesystem %s", img.FS)
		}
	case img.FS == "":
		return fmt.Errorf("image %s missing fs type", img.Name)
	default:
		return fmt.Errorf("unsupported filesystem %s for image %s", img.FS, img.Name)
	}

	if maxLabel > 0 {
		if img.FSLabel == "" {
			img.FSLabel = img.Name
		}
		if len(img.FSLabel) > maxLabel {
			return fmt.Errorf("fs label for %s '%s' is too long", img.Name, img.FSLabel)
		}
	}

	if img.FSUUID != "" {
		switch {
		case isFatFS(img.FS):
			if _, err := hex.DecodeString(img.FSUUID); err != nil || len(img.FSUUID) != 8 {
				return fmt.Errorf("incorrect UUID %s, should be 32-bit hexadecimal number", img.FSUUID)
			}
		case img.FS == "squashfs":
			return fmt.Errorf("setting the UUID is not supported for filesystem %s", img.FS)
		default:
			if _, err := debos.ParseGUID(img.FSUUID); err != nil {
				return fmt.Errorf("incorrect UUID %s: %w", img.FSUUID, err)
			}
		}
	}

	if isReadOnlyFS(img.FS) {
		if img.Size != "" {
			return fmt.Errorf("size is not supported for read-only filesystem %s", img.FS)
		}

		return nil
	}

	if img.Size == "" {
		return fmt.Errorf("image %s missing size", img.Name)
	}

	size, err := parseSize(img.Size)
	if err != nil {
		return fmt.Errorf("failed to parse size %s of image %s: %w", img.Size, img.Name, err)
	}
	if size <= 0 {
		return fmt.Errorf("size of image %s must be positive", img.Name)
	}
	img.size = size

	return nil
}

// Verify checks the properties of the image-filesystem action and registers
// the images for later actions.
func (a *ImageFilesystemAction) Verify(context *debos.Context) error {
	if len(a.Images) == 0 {
		return errors.New("at least one image is needed")
	}

	for idx := range a.Images {
		img := &a.Images[idx]
		if err := img.verify(context); err != nil {
			return err
		}

		context.FilesystemImages = append(context.FilesystemImages, debos.FilesystemImage{
			Name: img.Name,
			Path: img.Destination,
			Size: img.size,
		})
	}

	return nil
}

func (img *FilesystemImage) mkfsCommand(source, dest string, sectorSize int) []string {
	var cmdline []string

	switch {
	case img.FS == "ext2", img.FS == "ext3", img.FS == "ext4":
		cmdline = []string{"mkfs." + img.FS, "-L", img.FSLabel, "-d", source}
		if img.FSUUID != "" {
			cmdline = append(cmdline, "-U", img.FSUUID)
		}
		// Small filesystems default to 1KiB blocks, which can't be used
		// on disks with larger sectors
		if sectorSize > 1024 {
			cmdline = append(cmdline, "-b", strconv.Itoa(sectorSize))
		}
	case img.FS == "btrfs":
		cmdline = []string{"mkfs.btrfs", "-L", img.FSLabel, "--rootdir", source}
		if img.FSUUID != "" {
			cmdline = append(cmdline, "-U", img.FSUUID)
		}
	case isFatFS(img.FS):
		cmdline = []string{"mkfs.vfat", "-n", img.FSLabel}
		switch img.FS {
		case "fat12":
			cmdline = append(cmdline, "-F12")
		case "fat16":
			cmdline = append(cmdline, "-F16")
		case "fat32", "msdos", "vfat":
			cmdline = append(cmdline, "-F32")
		}
		if img.FSUUID != "" {
			cmdline = append(cmdline, "-i", img.FSUUID)
		}
		if sectorSize != 512 {
			cmdline = append(cmdline, "-S", strconv.Itoa(sectorSize))
		}
	case img.FS == "erofs":
		cmdline = []string{"mkfs.erofs", "-L", img.FSLabel}
		if img.FSUUID != "" {
			cmdline = append(cmdline, "-U", img.FSUUID)
		}
		cmdline = append(cmdline, img.MkfsOptions...)

		return append(cmdline, dest, source)
	case img.FS == "squashfs":
		cmdline = []string{"mksquashfs", source, dest, "-noappend", "-no-progress"}

		return append(cmdline, img.MkfsOptions...)
	}

	cmdline = append(cmdline, img.MkfsOptions...)

	return append(cmdline, dest)
}

// copyToFat copies the contents of source into the root of the FAT image,
// as mkfs.vfat can't fill the filesystem itself.
func copyToFat(name, source, dest string) error {
	entries, err := os.ReadDir(source)
	if err != nil {
		return fmt.Errorf("failed to read %s: %w", source, err)
	}

	if len(entries) == 0 {
		return nil
	}

	cmdline := []string{"mcopy", "-i", dest, "-s", "-p", "-m", "-Q"}
	for _, e := range entries {
		cmdline = append(cmdline, path.Join(source, e.Name()))
	}
	cmdline = append(cmdline, "::/")

	cmd := debos.Command{}
	// Don't fail on images whose size isn't a multiple of the track size
	cmd.AddEnv("MTOOLS_SKIP_CHECK=1")

	if err := cmd.Run("copying files to image "+name, cmdline...); err != nil {
		return fmt.Errorf("failed to copy files to %s: %w", dest, err)
	}

	return nil
}

func (img *FilesystemImage) create(context *debos.Context) error {
	// Clean the path as if it was absolute, so it can't escape the root
	source := path.Join(context.Rootdir, path.Clean("/"+img.Source))
	info, err := os.Stat(source)
	if err != nil {
		return fmt.Errorf("failed to find source of image %s: %w", img.Name, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("source %s of image %s is not a directory", img.Source, img.Name)
	}

	dest := path.Join(context.Artifactdir, img.Destination)
	if err := os.Remove(dest); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("failed to remove old image %s: %w", dest, err)
	}

	// Writable filesystems are created in a sparse file of the image size,
	// read-only ones are sized by the mkfs tool itself
	if img.size > 0 {
		f, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
		if err != nil {
			return fmt.Errorf("failed to create image %s: %w", dest, err)
		}
		if err := f.Truncate(img.size); err != nil {
			return errors.Join(fmt.Errorf("failed to resize image %s: %w", dest, err), f.Close())
		}
		if err := f.Close(); err != nil {
			return fmt.Errorf("failed to close image %s: %w", dest, err)
		}
	}

	if err := (debos.Command{}).Run("formatting image "+img.Name, img.mkfsCommand(source, dest, context.SectorSize)...); err != nil {
		return fmt.Errorf("failed to create image %s: %w", img.Name, err)
	}

	if isFatFS(img.FS) {
		return copyToFat(img.Name, source, dest)
	}

	return nil
}

// Run creates the filesystem images.
func (a *ImageFilesystemAction) Run(context *debos.Context) error {
	for idx := range a.Images {
		if err := a.Images[idx].create(context); err != nil {
			return err
		}
	}

	return nil
}

// PostMachineCleanup removes the images in case of any action failure.
func (a *ImageFilesystemAction) PostMachineCleanup(context *debos.Context) error {
	if context.State == debos.Success {
		return nil
	}

	for _, img := range a.Images {
		if img.Destination == "" {
			continue
		}

		dest := path.Join(context.Artifactdir, img.Destination)
		if err := os.Remove(dest); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("failed to remove image %s: %w", dest, err)
		}
	}

	return nil
}
