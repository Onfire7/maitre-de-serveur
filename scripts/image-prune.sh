#!/usr/bin/env bash
# Remove this project's old image builds from the builder's podman store
# (issue 91). `make publish` runs it after every publish, and `make
# image-prune` runs it alone (DRY=1 for a dry run).
#
# It removes only:
#   - localhost/maitre-server tags, and
#   - untagged images nothing builds on any more: the intermediate images
#     `make image` labelled dev.maitre.build=maitre-server (podman build
#     --layer-label), and a build whose tag a later build took (a rebuild
#     of the same dirty tree), which carries the Containerfile's
#     org.opencontainers.image.source label instead, and
#   - buildah working containers left by an interrupted build of ours.
# The store is shared with other projects, so it never runs a store-wide
# prune. Everything younger than IMAGE_MIN_AGE_HOURS is kept: several
# worktrees build into this one store, and a build in progress or an image
# not yet published is always recent. The IMAGE_KEEP newest builds are kept
# too, and so is each --keep reference. The Depot keeps its own copy of
# whatever it publishes (~/.maitre/depot), so a published build needs no
# local image.
#
# usage: image-prune.sh [-n] [--keep REF]...
#   -n          print what would be removed, remove nothing
#   --keep REF  never remove this image (e.g. the one just built)
# env: IMAGE_KEEP (default 3), IMAGE_MIN_AGE_HOURS (default 24)
set -u

REPO=localhost/maitre-server
LABEL=dev.maitre.build=maitre-server
# The final image is not layer-labelled; image/Containerfile gives it this.
SOURCE=org.opencontainers.image.source=https://github.com/Onfire7/maitre-de-serveur
KEEP_N=${IMAGE_KEEP:-3}
MIN_AGE_H=${IMAGE_MIN_AGE_HOURS:-24}
DRY=
declare -A KEEP_ID=()

while [ $# -gt 0 ]; do
	case "$1" in
	-n) DRY=1 ;;
	--keep)
		shift
		[ $# -gt 0 ] || { echo "image-prune: --keep needs an image" >&2; exit 2; }
		id=$(podman image inspect --format '{{.Id}}' "$1" 2>/dev/null) && KEEP_ID[$id]=1
		;;
	*) echo "image-prune: unknown argument $1" >&2; exit 2 ;;
	esac
	shift
done

cutoff=$(( $(date +%s) - MIN_AGE_H * 3600 ))
say() { echo "image-prune: $*"; }
rm_image() { # ref-or-id
	if [ -n "$DRY" ]; then say "would remove $1"; return 0; fi
	podman rmi "$1" >/dev/null 2>&1
}

# 1. Tagged builds: newest first, as "created id ref".
tagged=$(podman images --filter "reference=$REPO" --format '{{.Repository}}:{{.Tag}}' 2>/dev/null | grep -v ':<none>$' |
	while read -r ref; do
		podman image inspect --format "{{.Created.Unix}} {{.Id}} $ref" "$ref" 2>/dev/null
	done | sort -rn)

declare -A recent=()
kept=() removed=0
while read -r created id ref; do
	[ -n "${ref:-}" ] || continue
	if [ ${#recent[@]} -lt "$KEEP_N" ] || [ -n "${recent[$id]:-}" ]; then
		recent[$id]=1
	fi
	if [ -n "${recent[$id]:-}" ] || [ -n "${KEEP_ID[$id]:-}" ] || [ "$created" -ge "$cutoff" ]; then
		kept+=("$ref")
		continue
	fi
	rm_image "$ref" && removed=$((removed + 1))
done <<< "$tagged"

# 2. Stale working containers of our builds: older than the cutoff, and
# from one of our labelled images or a base image our Containerfile names.
bases=$(sed -n 's/^FROM[[:space:]]\+\([^[:space:]]\+\).*/\1/p' "$(dirname "$0")/../image/Containerfile" 2>/dev/null |
	while read -r b; do podman image inspect --format '{{.Id}}' "$b" 2>/dev/null; done)
podman ps -a --external --format '{{.ID}} {{.ImageID}} {{.Names}} {{.Created.Unix}}' 2>/dev/null |
	while read -r cid iid name created; do
		case "$name" in *-working-container) ;; *) continue ;; esac
		[ "$created" -lt "$cutoff" ] || continue
		ours=
		grep -q "^$iid" <<< "$bases" && ours=1
		[ -z "$ours" ] && [ "$(podman image inspect --format "{{index .Labels \"${LABEL%%=*}\"}}" "$iid" 2>/dev/null)" = "${LABEL#*=}" ] && ours=1
		[ -n "$ours" ] || continue
		if [ -n "$DRY" ]; then say "would remove working container $name"; else podman rm -f "$cid" >/dev/null 2>&1; fi
	done

# 3. Untagged images of ours that nothing builds on, older than the
# cutoff. Only those: podman does remove an image that a kept one builds
# on, which frees nothing (the kept image still holds the layers) and
# costs the next build its cache. Removing one leaves its parent with
# nothing built on it, so repeat until a pass removes nothing. A stage the
# final image only copies from (agent, selinux) ends in an image nothing
# builds on, so a day after it was built it goes, and the next build runs
# that stage again.
untagged() {
	for filter in "label=$LABEL" "label=$SOURCE"; do
		podman images --filter dangling=true --filter "$filter" --format '{{.ID}}' 2>/dev/null
	done | sort -u |
		while read -r id; do
			podman image inspect --format '{{.Created.Unix}} {{.Id}} {{len .RepoTags}}' "$id" 2>/dev/null
		done | awk -v c="$cutoff" '$1 < c && $3 == 0 { print $2 }'
}
layers=0
if [ -n "$DRY" ]; then
	layers=$(untagged | wc -l)
	say "would remove $layers untagged images older than ${MIN_AGE_H}h that nothing builds on, and the build layers only they use"
else
	for _ in 1 2 3 4 5 6 7 8; do
		gone=0
		for id in $(untagged); do
			[ -n "${KEEP_ID[$id]:-}" ] && continue
			podman rmi "$id" >/dev/null 2>&1 && gone=$((gone + 1))
		done
		layers=$((layers + gone))
		[ "$gone" -gt 0 ] || break
	done
fi

if [ -n "$DRY" ]; then
	say "dry run: would remove $removed of ${#kept[@]}+$removed $REPO tags"
else
	say "removed $removed $REPO tags and $layers untagged images nothing builds on"
fi
say "kept: ${kept[*]:-(none)}"
exit 0
