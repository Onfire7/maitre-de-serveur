package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/Onfire7/maitre-de-serveur/server/internal/ascii"
	"github.com/Onfire7/maitre-de-serveur/server/internal/depot"
	"github.com/Onfire7/maitre-de-serveur/server/internal/mdns"
)

// runDepot is the developer-side image and netboot server (decisions 79-88):
//
//	maitre depot publish <local image> [--name maitre-server] [--tag dev]
//	maitre depot ls
//	maitre depot serve [--listen :8080]
//	maitre depot prune [--min-age 24h] [-n]
func runDepot(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: maitre depot <publish|ls|serve|prune> [flags]")
	}
	switch args[0] {
	case "publish":
		return runDepotPublish(args[1:])
	case "ls":
		return runDepotLs(args[1:])
	case "serve":
		return runDepotServe(args[1:])
	case "prune":
		return runDepotPrune(args[1:])
	}
	return fmt.Errorf("maitre depot: unknown command %q", args[0])
}

func depotFlags(fs *flag.FlagSet) *string {
	return fs.String("dir", depot.DefaultDir(), "Depot directory")
}

func runDepotPublish(args []string) error {
	fs := flag.NewFlagSet("depot publish", flag.ContinueOnError)
	dir := depotFlags(fs)
	name := fs.String("name", "maitre-server", "image name in the Depot")
	tag := fs.String("tag", "dev", "tag in the Depot")
	netboot := fs.Bool("netboot", false, "also build the netboot files (kernel, live initramfs, squashed root, shim, GRUB) from this image")
	imageRef := fs.String("image-ref", "", "with --netboot: record this public reference in netboot.json as the image to install (CI); empty means the Depot supplies it")
	if err := fs.Parse(args); err != nil {
		return err
	}
	// Allow flags after the image as well as before it.
	if fs.NArg() > 1 {
		rest := fs.Args()
		if err := fs.Parse(rest[1:]); err != nil {
			return err
		}
		if fs.NArg() != 0 {
			return errors.New("usage: maitre depot publish <local image> [--name N] [--tag T]")
		}
		args = rest[:1]
	} else {
		args = fs.Args()
	}
	if len(args) != 1 {
		return errors.New("usage: maitre depot publish <local image> [--name N] [--tag T]")
	}
	image := args[0]
	l := depot.Layout{Dir: *dir}
	started := time.Now()
	if err := depot.Publish(context.Background(), l, image, *name, *tag, os.Stdout, os.Stderr); err != nil {
		return err
	}
	fmt.Printf("published %s as %s:%s in %s (%s)\n", image, *name, *tag, l.Images(), time.Since(started).Round(time.Second))
	// Boot files the Depot already has would otherwise boot an Installer
	// older than the image it installs (decision 266): rebuild them from
	// this image whether or not --netboot was given.
	if !*netboot && depot.HaveBootFiles(l) {
		fmt.Printf("rebuilding the netboot files in %s, which were built from an earlier image\n", l.Boot())
		*netboot = true
	}
	if *netboot {
		started = time.Now()
		if err := depot.BuildBootFiles(context.Background(), l, image, *imageRef, os.Stdout, os.Stderr); err != nil {
			return err
		}
		fmt.Printf("netboot files in %s (%s)\n", l.Boot(), time.Since(started).Round(time.Second))
	}
	return nil
}

// runDepotPrune drops manifests no tag points at any more, once they have
// been untagged for --min-age, and the blobs nothing else uses (issue 93).
func runDepotPrune(args []string) error {
	fs := flag.NewFlagSet("depot prune", flag.ContinueOnError)
	dir := depotFlags(fs)
	minAge := fs.Duration("min-age", 24*time.Hour, "keep a manifest until it has been untagged this long, and a blob until it is this old, so a pull already started can finish")
	dry := fs.Bool("n", false, "dry run: say what would be removed, change nothing")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("usage: maitre depot prune [--dir D] [--min-age 24h] [-n]")
	}
	r, err := depot.Prune(depot.Layout{Dir: *dir}, depot.PruneOptions{MinAge: *minAge, DryRun: *dry})
	if err != nil {
		return err
	}
	verb := "removed"
	if *dry {
		verb = "would remove"
	}
	fmt.Printf("depot prune: %s %d untagged manifests and %d blobs (%s); %d untagged manifests wait until they are %s untagged\n",
		verb, r.Manifests, r.Blobs, depot.FormatBytes(r.Bytes), r.Waiting, *minAge)
	return nil
}

func runDepotLs(args []string) error {
	fs := flag.NewFlagSet("depot ls", flag.ContinueOnError)
	dir := depotFlags(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	imgs, err := (&depot.Registry{Dir: depot.Layout{Dir: *dir}.Images()}).Images()
	if err != nil {
		return err
	}
	names := make([]string, 0, len(imgs))
	for n := range imgs {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		fmt.Printf("%s\t%s\n", n, strings.Join(imgs[n], " "))
	}
	return nil
}

func runDepotServe(args []string) error {
	fs := flag.NewFlagSet("depot serve", flag.ContinueOnError)
	dir := depotFlags(fs)
	listen := fs.String("listen", ":8080", "HTTP listen address (registry and netboot files)")
	noMDNS := fs.Bool("no-mdns", false, "do not publish "+depot.Hostname+" over mDNS")
	netboot := fs.Bool("netboot", false, "answer PXE clients (proxyDHCP + TFTP; needs root) so machines can install over the network")
	bootImage := fs.String("boot-image", "maitre-server:dev", "Depot image the netbooted Installer installs (name:tag)")
	iface := fs.String("interface", "", "interface to answer PXE on (default: the one with the LAN address)")
	serial := fs.Bool("serial", false, "netbooted machines also get a serial console on ttyS0 (for QEMU; real machines without one must not)")
	rebuild := fs.String("rebuild", "", "command run (with sh -c) when Enter is pressed, e.g. 'make image publish'; the registry keeps serving meanwhile")
	if err := fs.Parse(args); err != nil {
		return err
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	l := depot.Layout{Dir: *dir}
	for _, d := range []string{l.Images(), l.Boot()} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	imgs, _ := (&depot.Registry{Dir: l.Images()}).Images()
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ip, err := depot.LANAddress()
	if err != nil {
		log.Warn("no LAN address", "err", err)
		ip = "127.0.0.1"
	}
	if !*noMDNS {
		ad, err := mdns.PublishHosts([]string{depot.Hostname}, []string{ip})
		if err != nil {
			log.Warn("mDNS name not published (is avahi running?)", "name", depot.Hostname, "err", err)
		} else {
			defer ad.Close()
		}
		// Announce as a service too, so the Console can list every Depot on
		// the network, not just whoever won the maitre-depot.local name.
		host, _ := os.Hostname()
		sum := sha256.Sum256([]byte(host + "\x00" + l.Dir))
		id := hex.EncodeToString(sum[:])
		sad, err := mdns.Publish(mdns.InstanceName("Maître Depot on "+host, id), mdns.TypeDepot, uint16(port), map[string]string{
			"id": id, "name": host, "machine": l.Dir, "v": version,
		})
		if err != nil {
			log.Warn("mDNS service not published", "err", err)
		} else {
			defer sad.Close()
		}
	}
	srv := &http.Server{Handler: logging(log, depot.Handler(l, fmt.Sprintf("%s:%d", ip, port))), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()
	// grub.cfg is written whenever boot files exist, so a VM behind QEMU's NAT
	// (QEMU's own TFTP, no proxyDHCP) can netboot without --netboot.
	var bootHint, ref string
	if depot.HaveBootFiles(l) {
		imgName, imgTag, _ := strings.Cut(*bootImage, ":")
		if imgTag == "" {
			imgTag = "dev"
		}
		if tags, ok := imgs[imgName]; !ok || !slices.Contains(tags, imgTag) {
			return fmt.Errorf("boot image %s:%s is not in the Depot (have %v)", imgName, imgTag, imgs)
		}
		ref = fmt.Sprintf("%s:%d/%s:%s", ip, port, imgName, imgTag)
		if err := depot.WriteBootConfig(l, depot.BootParams{IP: ip, HTTPPort: port, Image: ref, Insecure: fmt.Sprintf("%s:%d", ip, port), Serial: *serial}); err != nil {
			return err
		}
		bootHint = fmt.Sprintf("  Netboot:  files ready; a netbooted machine installs %s\n            (proxyDHCP off: add --netboot with sudo so machines on the LAN find them)\n", ref)
	}
	if *netboot {
		if ref == "" {
			return fmt.Errorf("no netboot files in %s: run `maitre depot publish <image> --netboot` first", l.Boot())
		}
		ifname := *iface
		if ifname == "" {
			ifname, _ = depot.InterfaceFor(ip)
		}
		nb := &depot.Netboot{Layout: l, IP: net.ParseIP(ip).To4(), Interface: ifname, Log: log}
		if err := nb.Start(ctx); err != nil {
			return err
		}
		bootHint = fmt.Sprintf("  Netboot:  answering PXE on %s; machines that boot from the network install %s\n", ifname, ref)
	}
	fmt.Printf("\n%s\n\n  Maître Depot  %s\n\n", ascii.Banner(), l.Dir)
	fmt.Printf("  Registry: %s:%d  (also %s:%d)\n", ip, port, depot.Hostname, port)
	if bootHint != "" {
		fmt.Print(bootHint)
	} else {
		fmt.Printf("  Netboot:  no boot files (maitre depot publish <image> --netboot)\n")
	}
	fmt.Println()
	if len(imgs) == 0 {
		fmt.Printf("  No images yet. Publish one with:\n    maitre depot publish localhost/maitre-server:<tag>\n\n")
	}
	for n, tags := range imgs {
		for _, t := range tags {
			fmt.Printf("  Update a Node to: %s:%d/%s:%s\n", ip, port, n, t)
		}
	}
	fmt.Println()
	if *rebuild != "" {
		fmt.Printf("  Press Enter to rebuild and republish (%s).\n\n", *rebuild)
		go rebuildOnEnter(ctx, log, *rebuild, func() {
			if ref != "" {
				_ = depot.WriteBootConfig(l, depot.BootParams{IP: ip, HTTPPort: port, Image: ref, Insecure: fmt.Sprintf("%s:%d", ip, port), Serial: *serial})
			}
			imgs, _ := (&depot.Registry{Dir: l.Images()}).Images()
			for n, tags := range imgs {
				for _, t := range tags {
					fmt.Printf("  Update a Node to: %s:%d/%s:%s\n", ip, port, n, t)
				}
			}
			fmt.Printf("\n  Press Enter to rebuild again.\n\n")
		})
	}
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// rebuildOnEnter runs cmd each time a line arrives on stdin, as the user
// who invoked sudo when the Depot runs elevated for netboot (image builds
// belong to the user's podman, not root's).
func rebuildOnEnter(ctx context.Context, log *slog.Logger, cmd string, done func()) {
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		if ctx.Err() != nil {
			return
		}
		started := time.Now()
		fmt.Printf("\n  Rebuilding: %s\n\n", cmd)
		var c *exec.Cmd
		if os.Getuid() == 0 && os.Getenv("SUDO_USER") != "" {
			c = exec.CommandContext(ctx, "sudo", "-u", os.Getenv("SUDO_USER"), "-H", "--", "sh", "-c", cmd)
		} else {
			c = exec.CommandContext(ctx, "sh", "-c", cmd)
		}
		c.Stdout, c.Stderr = os.Stdout, os.Stderr
		if err := c.Run(); err != nil {
			log.Error("rebuild failed", "err", err)
			fmt.Printf("\n  Rebuild failed after %s. Press Enter to try again.\n\n", time.Since(started).Round(time.Second))
			continue
		}
		fmt.Printf("\n  Rebuilt and republished in %s.\n", time.Since(started).Round(time.Second))
		done()
	}
}

func logging(log *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		next.ServeHTTP(w, r)
		if strings.Contains(r.URL.Path, "/blobs/") && r.Method == http.MethodHead {
			return // skopeo probes every layer; too noisy
		}
		log.Info("http", "method", r.Method, "path", r.URL.Path, "from", r.RemoteAddr, "ms", time.Since(started).Milliseconds())
	})
}
