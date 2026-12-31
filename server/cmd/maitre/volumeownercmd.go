package main

import (
	"context"
	"errors"
	"flag"
	"os"
	"os/signal"
	"syscall"

	"github.com/Onfire7/maitre-de-serveur/server/internal/services"
)

// runVolumeOwner gives volumes to their container's user before the
// container starts (decision 339); Service units run it, not people.
func runVolumeOwner(args []string) error {
	fs := flag.NewFlagSet("volume-owner", flag.ExitOnError)
	image := fs.String("image", "", "the container's image")
	user := fs.String("user", "", "user[:group] the container runs as (default: the image's)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *image == "" || fs.NArg() == 0 {
		return errors.New("usage: maitre volume-owner -image IMAGE [-user USER[:GROUP]] FOLDER...")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return services.GiveVolumes(ctx, services.ExecRunner{}, *image, *user, fs.Args())
}
