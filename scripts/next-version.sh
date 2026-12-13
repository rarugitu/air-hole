#!/bin/sh
# Prints the next release tag for HEAD, following Conventional Commits in the
# commit subjects since the latest v* tag:
#   breaking change ("type!:" or "BREAKING CHANGE")  -> major (minor before 1.0)
#   feat                                             -> minor
#   anything else                                    -> patch
# With no tag yet it prints v0.1.0. Prints nothing if HEAD is already tagged
# or nothing changed since the last tag.
set -eu

if git describe --tags --exact-match --match 'v[0-9]*' HEAD >/dev/null 2>&1; then
	exit 0
fi
last=$(git describe --tags --abbrev=0 --match 'v[0-9]*.[0-9]*.[0-9]*' HEAD 2>/dev/null || true)
if [ -z "$last" ]; then
	echo v0.1.0
	exit 0
fi
log=$(git log --format='%s%n%b' "$last..HEAD")
[ -n "$log" ] || exit 0

ver=${last#v}
major=${ver%%.*}
rest=${ver#*.}
minor=${rest%%.*}
patch=${rest#*.}
patch=${patch%%[-+]*}

if printf '%s\n' "$log" | grep -Eq '^[a-z]+(\([^)]*\))?!:|BREAKING CHANGE'; then
	if [ "$major" -eq 0 ]; then
		minor=$((minor + 1)); patch=0
	else
		major=$((major + 1)); minor=0; patch=0
	fi
elif printf '%s\n' "$log" | grep -Eq '^feat(\([^)]*\))?:'; then
	minor=$((minor + 1)); patch=0
else
	patch=$((patch + 1))
fi
echo "v$major.$minor.$patch"
