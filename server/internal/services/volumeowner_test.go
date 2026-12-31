//go:build !windows

package services

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestTakeVolumeOwners(t *testing.T) {
	vols := map[string]string{"home": "/p/s/home", "data": "/p/s/data"}
	const base = "[Container]\nImage=example/app:1\nVolume=/p/s/home:/home/dev:Z,U\nVolume=/p/s/data:/data:z\nVolume=/srv/x:/x:U\n"
	u, cmd, err := takeVolumeOwners(fromText(base, srcTemplate), vols)
	if err != nil {
		t.Fatal(err)
	}
	if want := `/usr/bin/maitre volume-owner -image "example/app:1" "/p/s/home"`; cmd != want {
		t.Errorf("command %s, want %s", cmd, want)
	}
	// Only the Service's own volume loses U.
	if want := strings.Replace(base, "Z,U", "Z", 1); u.String() != want {
		t.Errorf("unit:\n%s", u)
	}
	if _, cmd, _ := takeVolumeOwners(u, vols); cmd != "" {
		t.Errorf("a unit done already gives %s", cmd)
	}
	_, cmd, _ = takeVolumeOwners(fromText(base+"User=app\nGroup=50\n", srcTemplate), vols)
	if !strings.Contains(cmd, ` -user "app:50" `) {
		t.Errorf("User and Group: %s", cmd)
	}
	for _, l := range []string{"UserNS=auto", "PodmanArgs=--uidmap 0:1:1", "Pod=a.pod"} {
		if u, cmd, _ := takeVolumeOwners(fromText(base+l+"\n", srcTemplate), vols); cmd != "" || u.String() != base+l+"\n" {
			t.Errorf("%s: Podman's U not kept: %s", l, cmd)
		}
	}
}

// imageRunner answers for one image: its user, and a folder as its files.
type imageRunner struct {
	user, root string
	missing    bool
	cmds       []string
}

func (r *imageRunner) Run(_ context.Context, name string, args ...string) (string, error) {
	c := name + " " + strings.Join(args, " ")
	r.cmds = append(r.cmds, c)
	switch {
	case strings.HasPrefix(c, "podman image exists") && r.missing:
		return "", errors.New("exit status 1")
	case strings.HasPrefix(c, "podman image inspect"):
		return "user=" + r.user + "\n", nil
	case strings.HasPrefix(c, "podman image mount"):
		return r.root + "\n", nil
	}
	return "", nil
}

func TestContainerUser(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "etc"), 0o755); err != nil {
		t.Fatal(err)
	}
	for f, body := range map[string]string{"passwd": "root:x:0:0::/:\ndev:x:1000:1001::/home/dev:\n", "group": "root:x:0:\nmedia:x:44:\n"} {
		if err := os.WriteFile(filepath.Join(root, "etc", f), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		image, unit string
		uid, gid    int
		fails       bool
	}{
		{image: "", uid: 0, gid: 0},
		{image: "dev", uid: 1000, gid: 1001},
		{image: "1000", uid: 1000, gid: 1001},
		{image: "472", uid: 472, gid: 0},
		{image: "dev:media", uid: 1000, gid: 44},
		{image: "dev:7", uid: 1000, gid: 7},
		{image: "dev", unit: "5:6", uid: 5, gid: 6},
		{image: "nobody-here", fails: true},
		{image: "dev:nogroup", fails: true},
	} {
		uid, gid, err := containerUser(context.Background(), &imageRunner{user: c.image, root: root}, "img", c.unit)
		if (err != nil) != c.fails || uid != c.uid || gid != c.gid {
			t.Errorf("image %q unit %q: %d:%d, %v", c.image, c.unit, uid, gid, err)
		}
	}
	r := &imageRunner{missing: true}
	if _, _, err := containerUser(context.Background(), r, "img", ""); err != nil || !strings.Contains(strings.Join(r.cmds, "\n"), "podman pull -q img") {
		t.Errorf("missing image not pulled: %v %v", err, r.cmds)
	}
}

// Without root a file can still go to another group its owner is in.
func TestGiveVolume(t *testing.T) {
	uid, own := os.Getuid(), os.Getgid()
	other := -1
	groups, _ := os.Getgroups()
	for _, g := range groups {
		if g != own {
			other = g
		}
	}
	if other < 0 {
		t.Skip("needs a second group")
	}
	gidOf := func(p string) int {
		fi, err := os.Lstat(p)
		if err != nil {
			t.Fatal(err)
		}
		return int(fi.Sys().(*syscall.Stat_t).Gid)
	}
	outside := filepath.Join(t.TempDir(), "outside")
	dir := t.TempDir()
	deep := filepath.Join(dir, "a", "b", "file")
	if err := os.MkdirAll(filepath.Dir(deep), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{outside, deep} {
		if err := os.WriteFile(f, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{dir, filepath.Join(dir, "a"), filepath.Dir(deep), deep, outside, link} {
		if err := os.Lchown(p, uid, own); err != nil {
			t.Fatal(err)
		}
	}

	if err := giveVolume(dir, uid, other); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{dir, deep, link} {
		if gidOf(p) != other {
			t.Errorf("%s not given", p)
		}
	}
	if gidOf(outside) != own {
		t.Error("followed a link out of the volume")
	}

	// The top folder is right: nothing below is touched.
	if err := os.Chown(deep, uid, own); err != nil {
		t.Fatal(err)
	}
	if err := giveVolume(dir, uid, other); err != nil {
		t.Fatal(err)
	}
	if gidOf(deep) != own {
		t.Error("walked a volume whose folder is right")
	}
}
