package services

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"strings"

	maitrev1 "github.com/Onfire7/maitre-de-serveur/server/gen/maitre/v1"
	"github.com/Onfire7/maitre-de-serveur/server/internal/quadlet/parser"
)

// Volumes that belong to their container's user (decision 339). An entry
// asks with Podman's U option, and Podman then checks the owner of every
// file at every start, before the container runs. On Avalon t3-code's home,
// over 440,000 files, took longer than the 15 minutes a start may last. So
// the Node takes U off the line and runs `maitre volume-owner` before the
// container instead, which looks at the volume's top folder and walks the
// rest only when that has another owner.

// maitreBinary is where the Node image keeps this program.
const maitreBinary = "/usr/bin/maitre"

// ownUserKeys are the [Container] keys that change which host user the
// container's is, or can. A unit with one keeps Podman's U, which knows.
var ownUserKeys = []string{"UserNS", "UIDMap", "GIDMap", "SubUIDMap", "SubGIDMap", "RemapUsers", "RemapUid", "RemapGid", "Pod", "Rootfs", "PodmanArgs", "GlobalArgs"}

// takeVolumeOwners takes the U option off the unit's lines for the
// Service's volumes, and returns the ExecStartPre= command that does its
// work, or "" when there is nothing to do.
func takeVolumeOwners(u unit, vols map[string]string) (unit, string, error) {
	parsed := parser.NewUnitFile()
	if err := parsed.Parse(u.String()); err != nil {
		return nil, "", fmt.Errorf("quadlet unit: %w", err)
	}
	for _, k := range ownUserKeys {
		if parsed.HasKey("Container", k) {
			return u, "", nil
		}
	}
	image, _ := parsed.Lookup("Container", "Image")
	if image == "" || strings.HasSuffix(image, ".image") || strings.HasSuffix(image, ".build") {
		return u, "", nil
	}
	ours := map[string]bool{}
	for _, dir := range vols {
		ours[dir] = true
	}
	var dirs []string
	out := u.mapContainer(func(l line) (line, bool) {
		k, v, ok := keyValue(l.text)
		if !ok || k != "Volume" {
			return l, true
		}
		parts := strings.SplitN(strings.TrimSpace(v), ":", 3)
		if len(parts) != 3 || !ours[parts[0]] {
			return l, true
		}
		var opts []string
		found := false
		for _, o := range strings.Split(parts[2], ",") {
			if o == "U" {
				found = true
			} else {
				opts = append(opts, o)
			}
		}
		if !found {
			return l, true
		}
		dirs = append(dirs, parts[0])
		text := "Volume=" + parts[0] + ":" + parts[1]
		if len(opts) > 0 {
			text += ":" + strings.Join(opts, ",")
		}
		return line{text, l.source}, true
	})
	if len(dirs) == 0 {
		return u, "", nil
	}
	cmd := maitreBinary + " volume-owner -image " + execArg(image)
	user, _ := parsed.Lookup("Container", "User")
	group, _ := parsed.Lookup("Container", "Group")
	if group != "" {
		if user == "" {
			// Quadlet refuses Group= alone; its message is the clearer one.
			return u, "", nil
		}
		user += ":" + group
	}
	if user != "" {
		cmd += " -user " + execArg(user)
	}
	for _, d := range dirs {
		cmd += " " + execArg(d)
	}
	return out, cmd, nil
}

// checksEveryFile says whether an installed unit of the Service, from a
// Node before decision 339, still has Podman check its volumes' files.
func (m *Manager) checksEveryFile(ctx context.Context, spec *maitrev1.ServiceSpec) bool {
	vols, _, err := m.layout(ctx, spec)
	if err != nil {
		return false
	}
	for _, c := range components(spec) {
		body, err := os.ReadFile(m.unitPath(unitBase(spec.GetName(), c) + ".container"))
		if err != nil {
			continue
		}
		if _, cmd, err := takeVolumeOwners(fromText(string(body), srcAgent), vols); err == nil && cmd != "" {
			return true
		}
	}
	return false
}

// GiveVolumes gives each folder to the user a container of image runs as
// (user, or the image's own when empty). It is `maitre volume-owner`.
func GiveVolumes(ctx context.Context, run Runner, image, user string, dirs []string) error {
	uid, gid, err := containerUser(ctx, run, image, user)
	if err != nil {
		return fmt.Errorf("the user of %s: %w", image, err)
	}
	for _, dir := range dirs {
		if err := giveVolume(dir, uid, gid); err != nil {
			return fmt.Errorf("give %s to %d:%d: %w", dir, uid, gid, err)
		}
	}
	return nil
}

// giveVolume gives a folder and all in it to uid and gid, unless the folder
// itself is theirs already. The folder goes last, so a pass that was cut
// short is taken up again by the next. os.Root keeps the walk inside the
// folder whatever symbolic links a container left there.
func giveVolume(dir string, uid, gid int) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	top, err := root.Stat(".")
	if err != nil {
		return err
	}
	if ownedBy(top, uid, gid) {
		return nil
	}
	err = fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err == nil && p != "." {
			var fi fs.FileInfo
			if fi, err = d.Info(); err == nil && !ownedBy(fi, uid, gid) {
				err = root.Lchown(p, uid, gid)
			}
		}
		if errors.Is(err, fs.ErrNotExist) {
			return nil // removed meanwhile
		}
		return err
	})
	if err != nil {
		return err
	}
	return root.Chown(".", uid, gid)
}

// containerUser is the uid and gid a container of image runs as, worked out
// as Podman does: user[:group], names looked up in the image's own files, a
// user without a group taking its own there, and 0 when it has none.
func containerUser(ctx context.Context, run Runner, image, user string) (uid, gid int, err error) {
	if _, err := run.Run(ctx, "podman", "image", "exists", image); err != nil {
		// As podman run would, a moment later.
		if _, err := run.Run(ctx, "podman", "pull", "-q", image); err != nil {
			return 0, 0, err
		}
	}
	if user == "" {
		out, err := run.Run(ctx, "podman", "image", "inspect", "--format", "user={{.Config.User}}", image)
		if err != nil {
			return 0, 0, err
		}
		found := false
		for _, l := range strings.Split(out, "\n") {
			if v, ok := strings.CutPrefix(strings.TrimSpace(l), "user="); ok {
				user, found = v, true
			}
		}
		if !found {
			return 0, 0, fmt.Errorf("podman image inspect said %q", out)
		}
	}
	if user == "" {
		return 0, 0, nil
	}
	name, group, _ := strings.Cut(user, ":")
	uid, uidErr := strconv.Atoi(name)
	gid, gidErr := strconv.Atoi(group)
	if uidErr == nil && gidErr == nil {
		return uid, gid, nil
	}
	out, err := run.Run(ctx, "podman", "image", "mount", image)
	if err != nil {
		return 0, 0, err
	}
	defer func() { _, _ = run.Run(ctx, "podman", "image", "unmount", image) }()
	lines := strings.Split(strings.TrimSpace(out), "\n")
	root, err := os.OpenRoot(strings.TrimSpace(lines[len(lines)-1]))
	if err != nil {
		return 0, 0, err
	}
	defer root.Close()

	primary := 0
	entry, err := lookupID(root, "etc/passwd", name)
	switch {
	case err != nil:
		return 0, 0, err
	case entry != nil && len(entry) > 3:
		if uid, err = strconv.Atoi(entry[2]); err != nil {
			return 0, 0, fmt.Errorf("etc/passwd: uid of %s: %w", name, err)
		}
		if primary, err = strconv.Atoi(entry[3]); err != nil {
			return 0, 0, fmt.Errorf("etc/passwd: gid of %s: %w", name, err)
		}
	case uidErr != nil:
		return 0, 0, fmt.Errorf("no user %q in the image", name)
	}
	if group == "" {
		return uid, primary, nil
	}
	if gidErr == nil {
		return uid, gid, nil
	}
	entry, err = lookupID(root, "etc/group", group)
	if err != nil {
		return 0, 0, err
	}
	if len(entry) < 3 {
		return 0, 0, fmt.Errorf("no group %q in the image", group)
	}
	if gid, err = strconv.Atoi(entry[2]); err != nil {
		return 0, 0, fmt.Errorf("etc/group: gid of %s: %w", group, err)
	}
	return uid, gid, nil
}

// lookupID is the first line of a passwd or group file whose name or id is
// key, split at its colons; nil when there is none or no such file.
func lookupID(root *os.Root, file, key string) ([]string, error) {
	f, err := root.Open(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if e := strings.Split(sc.Text(), ":"); len(e) >= 3 && (e[0] == key || e[2] == key) {
			return e, nil
		}
	}
	return nil, sc.Err()
}
