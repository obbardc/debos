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

The images which have a mountpoint are set up for the 'filesystem-deploy'
action, which writes '/etc/fstab' and the root filesystem, i.e. the image with
the mountpoint '/', to '/etc/kernel/cmdline' in the target filesystem. As these
files are part of the images, 'filesystem-deploy' has to come before this
action in the recipe. Actions in between can use them, e.g. to install a kernel
with the right command line.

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
	      mountpoint: path
	      options: list of options
	      fsck: bool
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
Defaults to the mountpoint, or to '/' if the image has no mountpoint. The
contents of the mountpoints of other images below the source are left out,
e.g. /boot/efi in an image of '/', keeping only the empty directories to mount
them on. Directories put into other images which have no mountpoint are not
left out.

- mountpoint -- path in the target filesystem where the image is mounted. The
image gets an entry in '/etc/fstab' using its filesystem UUID, which is
generated if 'fsuuid' isn't set. The mountpoint directory is created in the
target filesystem if it doesn't exist. Must be unique. Not supported for
'squashfs', which has no UUID.
Mountpoints are only supported in one image-filesystem action of a recipe.

- options -- list of options to be added to the entry of the image in
'/etc/fstab'. Only allowed if 'mountpoint' is set.

- fsck -- if set to `false`, then set fs_passno (man fstab) to 0 meaning no
filesystem checks at boot time. By default is set to `true` allowing checks on
boot.

- fslabel -- label for the filesystem. Defaults to the name of the image. Not
supported for 'squashfs'.

- fsuuid -- filesystem UUID string. Supported for 'ext2', 'ext3', 'ext4',
'btrfs' and 'erofs' in GUID format, and for 'vfat' as a 32-bit hexadecimal
number.

- mkfsoptions -- list of additional arguments passed as-is to the mkfs
command, after the arguments debos sets itself.

	# Example: ESP and root filesystem images, with /etc/fstab and
	# /etc/kernel/cmdline set up for them
	- action: filesystem-deploy

	- action: image-filesystem
	  images:
	    - name: esp
	      fs: vfat
	      size: 256MiB
	      mountpoint: /boot/efi
	    - name: root
	      destination: rootfs.img
	      fs: ext4
	      size: 4GiB
	      mountpoint: /
*/
package actions

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/go-debos/debos"
	"github.com/google/uuid"
)

// FilesystemImage describes an image created by the image-filesystem action.
type FilesystemImage struct {
	Name        string
	Destination string
	FS          string
	Size        string
	Source      string
	Mountpoint  string
	Options     []string
	Fsck        bool `yaml:"fsck"`
	FSLabel     string
	FSUUID      string
	MkfsOptions []string

	size int64
}

// UnmarshalYAML decodes an image from the recipe, with fsck enabled by
// default.
func (img *FilesystemImage) UnmarshalYAML(unmarshal func(any) error) error {
	type rawImage FilesystemImage
	raw := rawImage{Fsck: true}
	if err := unmarshal(&raw); err != nil {
		return err
	}
	*img = FilesystemImage(raw)

	return nil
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

	if img.Mountpoint != "" {
		if !path.IsAbs(img.Mountpoint) {
			return fmt.Errorf("mountpoint %s of image %s must be an absolute path", img.Mountpoint, img.Name)
		}
		img.Mountpoint = path.Clean(img.Mountpoint)

		for _, other := range context.FilesystemImages {
			if other.Mountpoint == img.Mountpoint {
				return fmt.Errorf("mountpoint %s is used by multiple images", img.Mountpoint)
			}
		}
	} else if len(img.Options) > 0 {
		return fmt.Errorf("options set for image %s which has no mountpoint", img.Name)
	}

	if img.Source == "" {
		img.Source = img.Mountpoint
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
		// TODO: squashfs has neither a UUID nor a label, so it could only
		// be referred to by its partition (PARTUUID or PARTLABEL), which
		// isn't known until image-assemble runs after the build.
		if img.Mountpoint != "" {
			return fmt.Errorf("mountpoint is not supported for filesystem %s, which has no UUID", img.FS)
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
			Name:       img.Name,
			Path:       img.Destination,
			Size:       img.size,
			Mountpoint: img.Mountpoint,
		})
	}

	return a.setupFSTab(context)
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

// isBelow returns whether the absolute path p is strictly below dir.
func isBelow(p, dir string) bool {
	rel, err := filepath.Rel(dir, p)

	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, "../")
}

// nestedMountpoints returns the mountpoints of other images below the source
// of img, leaving out those below another one of them.
func (img *FilesystemImage) nestedMountpoints(images []debos.FilesystemImage) []string {
	source := path.Clean("/" + img.Source)

	var nested []string
	for _, other := range images {
		if other.Name != img.Name && other.Mountpoint != "" && isBelow(other.Mountpoint, source) {
			nested = append(nested, other.Mountpoint)
		}
	}

	// Parents sort before their children
	slices.Sort(nested)

	var top []string
	for _, m := range nested {
		if len(top) == 0 || !isBelow(m, top[len(top)-1]) {
			top = append(top, m)
		}
	}

	return top
}

// hideMountpoints moves the given mountpoints in the target filesystem aside
// to the scratch directory and puts empty directories with the same
// ownership and permissions in their place, so that the files of other
// images don't end up in this one as well. The returned function moves them
// back.
func hideMountpoints(context *debos.Context, mountpoints []string) (func() error, error) {
	if len(mountpoints) == 0 {
		return func() error { return nil }, nil
	}

	aside, err := os.MkdirTemp(context.Scratchdir, "image-filesystem-")
	if err != nil {
		return nil, fmt.Errorf("failed to create directory to hide mountpoints in: %w", err)
	}

	type hiddenDir struct{ dir, moved string }
	var hidden []hiddenDir

	restore := func() error {
		var errs []error
		for _, h := range slices.Backward(hidden) {
			if err := os.Remove(h.dir); err != nil && !errors.Is(err, os.ErrNotExist) {
				errs = append(errs, fmt.Errorf("failed to remove empty mountpoint %s: %w", h.dir, err))

				continue
			}
			if err := os.Rename(h.moved, h.dir); err != nil {
				errs = append(errs, fmt.Errorf("failed to restore mountpoint %s: %w", h.dir, err))
			}
		}
		if len(errs) == 0 {
			if err := os.Remove(aside); err != nil {
				errs = append(errs, fmt.Errorf("failed to remove %s: %w", aside, err))
			}
		}

		return errors.Join(errs...)
	}

	for idx, m := range mountpoints {
		dir := path.Join(context.Rootdir, m)
		info, err := os.Lstat(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, errors.Join(fmt.Errorf("failed to stat mountpoint %s: %w", m, err), restore())
		}
		if !info.IsDir() {
			return nil, errors.Join(fmt.Errorf("mountpoint %s is not a directory", m), restore())
		}

		moved := path.Join(aside, strconv.Itoa(idx))
		if err := os.Rename(dir, moved); err != nil {
			return nil, errors.Join(fmt.Errorf("failed to move mountpoint %s aside: %w", m, err), restore())
		}
		hidden = append(hidden, hiddenDir{dir, moved})

		err = os.Mkdir(dir, 0o700)
		if err == nil {
			if st, ok := info.Sys().(*syscall.Stat_t); ok {
				err = os.Lchown(dir, int(st.Uid), int(st.Gid))
			}
		}
		if err == nil {
			err = os.Chmod(dir, info.Mode()&(os.ModePerm|os.ModeSetuid|os.ModeSetgid|os.ModeSticky))
		}
		if err != nil {
			return nil, errors.Join(fmt.Errorf("failed to create empty mountpoint %s: %w", m, err), restore())
		}
	}

	return restore, nil
}

func (img *FilesystemImage) create(context *debos.Context) (err error) {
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

	restore, err := hideMountpoints(context, img.nestedMountpoints(context.FilesystemImages))
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, restore())
	}()

	if err := (debos.Command{}).Run("formatting image "+img.Name, img.mkfsCommand(source, dest, context.SectorSize)...); err != nil {
		return fmt.Errorf("failed to create image %s: %w", img.Name, err)
	}

	if isFatFS(img.FS) {
		return copyToFat(img.Name, source, dest)
	}

	return nil
}

// generateUUID returns a random filesystem UUID in the format mkfs takes for
// the filesystem.
func (img *FilesystemImage) generateUUID() (string, error) {
	if !isFatFS(img.FS) {
		return uuid.NewString(), nil
	}

	id := make([]byte, 4)
	if _, err := rand.Read(id); err != nil {
		return "", fmt.Errorf("failed to generate volume ID: %w", err)
	}

	return hex.EncodeToString(id), nil
}

// fstabUUID returns the filesystem UUID in the form blkid and udev report it,
// which /etc/fstab must use.
func (img *FilesystemImage) fstabUUID() string {
	if isFatFS(img.FS) {
		return strings.ToUpper(img.FSUUID[:4] + "-" + img.FSUUID[4:])
	}

	return strings.ToLower(img.FSUUID)
}

// generateFSTab returns the /etc/fstab entries for the images with a
// mountpoint, parents before their children.
func generateFSTab(images []FilesystemImage) string {
	var mounted []FilesystemImage
	for _, img := range images {
		if img.Mountpoint != "" {
			mounted = append(mounted, img)
		}
	}

	slices.SortStableFunc(mounted, func(a, b FilesystemImage) int {
		depth := func(m string) int {
			if m == "/" {
				return 0
			}

			return strings.Count(m, "/")
		}

		return depth(a.Mountpoint) - depth(b.Mountpoint)
	})

	var fstab strings.Builder
	for _, img := range mounted {
		options := append([]string{"defaults"}, img.Options...)

		passno := 0
		if img.Fsck {
			passno = 2
			if img.Mountpoint == "/" {
				passno = 1
			}
		}

		fsType := img.FS
		if isFatFS(img.FS) {
			fsType = "vfat"
		}

		fmt.Fprintf(&fstab, "UUID=%s\t%s\t%s\t%s\t0\t%d\n",
			img.fstabUUID(), img.Mountpoint, fsType, strings.Join(options, ","), passno)
	}

	return fstab.String()
}

// setupFSTab picks the filesystem UUIDs of the images with a mountpoint and
// sets up the /etc/fstab entries and root= kernel argument for them, which
// filesystem-deploy writes into the target filesystem. That happens before
// this action runs, as the files are part of the images, so it is done here
// rather than in Run. The UUIDs picked when Verify runs on the host aren't
// used, as Verify runs again in the fake machine.
func (a *ImageFilesystemAction) setupFSTab(context *debos.Context) error {
	var root *FilesystemImage
	mounted := false
	for idx := range a.Images {
		img := &a.Images[idx]
		if img.Mountpoint == "" {
			continue
		}
		mounted = true

		if img.FSUUID == "" {
			id, err := img.generateUUID()
			if err != nil {
				return err
			}
			img.FSUUID = id
		}

		if img.Mountpoint == "/" {
			root = img
		}
	}

	if !mounted {
		return nil
	}

	// TODO: Generate /etc/fstab from the images of all image-filesystem
	// actions, to support mountpoints in more than one of them.
	if context.ImageFSTab.Len() > 0 {
		return errors.New("mountpoints are only supported in one image-filesystem action")
	}

	context.ImageFSTab.WriteString(generateFSTab(a.Images))
	if root != nil {
		context.ImageKernelRoot = "root=UUID=" + root.fstabUUID()
	}

	return nil
}

// createMountpoints creates the mountpoints of the images in the target
// filesystem, so that they are in the images they are mounted on.
func (a *ImageFilesystemAction) createMountpoints(context *debos.Context) error {
	for _, img := range a.Images {
		if img.Mountpoint == "" {
			continue
		}

		if err := os.MkdirAll(path.Join(context.Rootdir, img.Mountpoint), 0o755); err != nil {
			return fmt.Errorf("failed to create mountpoint %s: %w", img.Mountpoint, err)
		}
	}

	return nil
}

// Run creates the filesystem images.
func (a *ImageFilesystemAction) Run(context *debos.Context) error {
	if err := a.createMountpoints(context); err != nil {
		return err
	}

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
