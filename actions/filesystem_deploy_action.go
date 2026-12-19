/*
FilesystemDeploy Action

Deploy prepared root filesystem to output image by copying the files from the
temporary scratch directory to the mounted image and optionally creates various
configuration files for the image: '/etc/fstab' and '/etc/kernel/cmdline'. This
action requires 'image-partition' action to be executed before it.

After this action has ran, subsequent actions are executed on the mounted output
image.

	# Yaml syntax:
	- action: filesystem-deploy
	  setup-fstab: bool
	  setup-kernel-cmdline: bool
	  append-kernel-cmdline: arguments

Optional properties:

- setup-fstab -- generate '/etc/fstab' file according to information provided
by 'image-partition' action. If an existing '/etc/fstab' is present,
it is overwritten. By default is 'true'.

- setup-kernel-cmdline -- add location of root partition to '/etc/kernel/cmdline'
file on target image. By default is 'true'.

- append-kernel-cmdline -- additional kernel command line arguments passed to kernel.
*/
package actions

import (
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path"
	"strings"

	"github.com/go-debos/debos"
)

// FilesystemDeployAction implements the filesystem-deploy action.
type FilesystemDeployAction struct {
	debos.BaseAction `yaml:",inline"`

	SetupFSTab          bool   `yaml:"setup-fstab"`
	SetupKernelCmdline  bool   `yaml:"setup-kernel-cmdline"`
	AppendKernelCmdline string `yaml:"append-kernel-cmdline"`
}

// NewFilesystemDeployAction returns a new FilesystemDeployAction.
func NewFilesystemDeployAction() *FilesystemDeployAction {
	fd := &FilesystemDeployAction{SetupFSTab: true, SetupKernelCmdline: true}
	fd.Description = "Deploying filesystem"

	return fd
}

func (fd *FilesystemDeployAction) setupFSTab(context *debos.Context) error {
	if context.ImageFSTab.Len() == 0 {
		return errors.New("fstab not generated, missing image-partition action?")
	}

	return writeFSTab(context.Rootdir, &context.ImageFSTab)
}

func (fd *FilesystemDeployAction) setupKernelCmdline(context *debos.Context) error {
	args := []string{context.ImageKernelRoot}
	if fd.AppendKernelCmdline != "" {
		args = append(args, fd.AppendKernelCmdline)
	}

	return appendKernelCmdline(context.Rootdir, args...)
}

// writeFSTab writes fstab to /etc/fstab of rootdir, replacing any existing
// one.
func writeFSTab(rootdir string, fstab io.Reader) (err error) {
	log.Print("Setting up /etc/fstab")

	err = os.MkdirAll(path.Join(rootdir, "etc"), 0o755)
	if err != nil {
		return fmt.Errorf("couldn't create etc in image: %w", err)
	}

	f, err := os.OpenFile(path.Join(rootdir, "etc/fstab"), os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return fmt.Errorf("couldn't open /etc/fstab: %w", err)
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("couldn't close /etc/fstab: %w", closeErr))
		}
	}()

	_, err = io.Copy(f, fstab)
	if err != nil {
		return fmt.Errorf("couldn't write /etc/fstab: %w", err)
	}

	return nil
}

// appendKernelCmdline appends args to /etc/kernel/cmdline of rootdir.
func appendKernelCmdline(rootdir string, args ...string) (err error) {
	log.Print("Setting up /etc/kernel/cmdline")

	err = os.MkdirAll(path.Join(rootdir, "etc", "kernel"), 0o755)
	if err != nil {
		return fmt.Errorf("couldn't create etc/kernel in image: %w", err)
	}
	path := path.Join(rootdir, "etc/kernel/cmdline")
	current, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("couldn't read /etc/kernel/cmdline: %w", err)
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o755)
	if err != nil {
		return fmt.Errorf("couldn't open /etc/kernel/cmdline: %w", err)
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("couldn't close /etc/kernel/cmdline: %w", closeErr))
		}
	}()

	cmdline := append([]string{strings.TrimSpace(string(current))}, args...)

	_, err = f.WriteString(strings.Join(cmdline, " ") + "\n")
	if err != nil {
		return fmt.Errorf("couldn't write /etc/kernel/cmdline: %w", err)
	}

	return nil
}

// Run runs the filesystem-deploy action.
func (fd *FilesystemDeployAction) Run(context *debos.Context) error {
	/* Copying files is actually silly hafd, one has to keep permissions, ACL's
	 * extended attribute, misc, other. Leave it to cp...
	 */
	err := debos.Command{}.Run("deploy to image", "cp", "-a", context.Rootdir+"/.", context.ImageMntDir)
	if err != nil {
		return fmt.Errorf("rootfs deploy failed: %w", err)
	}
	context.Rootdir = context.ImageMntDir
	context.Origins["filesystem"] = context.ImageMntDir

	if fd.SetupFSTab {
		err = fd.setupFSTab(context)
		if err != nil {
			return err
		}
	}
	if fd.SetupKernelCmdline {
		err = fd.setupKernelCmdline(context)
		if err != nil {
			return err
		}
	}

	return nil
}
