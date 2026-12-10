#!/bin/sh
# Compares maitre_nested_container_t with container_t in the installed
# policy, one permission per line. It fails when container_t has anything
# the Maître type lacks, or the Maître type has anything beyond the
# additions listed in maitre_nested.expected (ADR 0013), so an update of
# container-selinux that changes container_t fails the image build
# instead of quietly drifting. Needs setools-console.
set -eu
here=$(dirname "$0")
P=$(ls /etc/selinux/targeted/policy/policy.*)
# "allow S T:C { p q }; [ b ]:True" -> "T:C p [ b ]:True" per permission,
# with the type itself written X.
expand() {
	sed -E "s/\b$1\b/X/g" | awk '
	/^allow / {
		cond = ""; if (match($0, /\[ [^]]* \]:[A-Za-z]+/)) cond = " " substr($0, RSTART, RLENGTH)
		line = $0; sub(/;.*/, "", line); split(line, w, " ")
		perms = line; sub(/^allow [^ ]+ [^ ]+ /, "", perms); gsub(/[{}]/, "", perms)
		n = split(perms, p, " "); for (i = 1; i <= n; i++) if (p[i] != "") print w[3], p[i] cond
		next
	}
	{ print }' | sort -u
}
t=$(mktemp -d)
{ sesearch -A -s container_t "$P"; sesearch -T -s container_t "$P"; } | expand container_t >"$t/a"
{ sesearch -A -s maitre_nested_container_t "$P"; sesearch -T -s maitre_nested_container_t "$P"; } | expand maitre_nested_container_t >"$t/b"
comm -23 "$t/a" "$t/b" >"$t/missing"
comm -13 "$t/a" "$t/b" >"$t/added"
grep -v '^#' "$here/maitre_nested.expected" | sort -u >"$t/expected"
ok=true
if [ -s "$t/missing" ]; then echo "container_t has, maitre_nested_container_t lacks:"; cat "$t/missing"; ok=false; fi
if ! cmp -s "$t/added" "$t/expected"; then echo "additions differ from maitre_nested.expected:"; diff "$t/expected" "$t/added" || true; ok=false; fi
$ok && echo "maitre_nested_container_t is container_t plus $(wc -l <"$t/expected") expected permissions"
$ok
