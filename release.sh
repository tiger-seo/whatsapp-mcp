#!/bin/sh
set -eu

usage() {
    printf 'Usage: %s [VERSION | --patch | --minor]\n' "$0"
    printf 'VERSION is X.Y.Z (optional v prefix). With no argument, prompt for a version.\n'
    printf 'After confirmation, push a tag for origin/main to create a draft release.\n'
}

die() {
    printf 'Error: %s\n' "$*" >&2
    exit 1
}

[ "$#" -le 1 ] || die 'Pass at most one version or bump option.'
arg=${1-}
number='(0|[1-9][0-9]{0,8})'
version_re="$number[.]$number[.]$number"

check_origin() {
    fetch_url=$(git remote get-url origin)
    push_urls=$(git remote get-url --push --all origin)
    [ "$fetch_url" = "$push_urls" ] || die 'origin must have one push URL matching its fetch URL.'
}

case "$arg" in
    -h|--help) usage; exit 0 ;;
    -p|--patch|-m|--minor)
        check_origin
        refs=$(git ls-remote --tags --refs --sort=-version:refname origin 'v*')
        current=$(printf '%s\n' "$refs" | awk -v pattern="^refs/tags/v$version_re\$" '
            $2 ~ pattern { sub(/^refs\/tags\/v/, "", $2); print $2; exit }
        ')
        [ -n "$current" ] || die 'No stable release tag on origin. Pass an explicit initial version.'
        major=${current%%.*}
        rest=${current#*.}
        minor=${rest%%.*}
        patch=${rest#*.}
        case "$arg" in
            -p|--patch) version="$major.$minor.$((patch + 1))" ;;
            -m|--minor) version="$major.$((minor + 1)).0" ;;
        esac
        ;;
    '')
        printf 'Version to release (e.g. 0.1.0): '
        IFS= read -r version || die 'No version provided.'
        ;;
    -*) usage >&2; die "Unknown option: $arg" ;;
    *) version=$arg ;;
esac

version=${version#v}
printf '%s\n' "$version" | LC_ALL=C grep -qEx "$version_re" || die 'Expected X.Y.Z with 1 to 9 digits per component and no leading zeros.'
tag=v$version
ref=refs/tags/$tag
git check-ref-format "$ref" || die 'Invalid version tag.'
check_origin

if git show-ref --verify --quiet "$ref"; then
    die "$tag already exists locally. Verify it before retrying."
fi
existing=$(git ls-remote --tags --refs origin "$ref")
[ -z "$existing" ] || die "$tag already exists on origin."

git fetch --no-tags origin refs/heads/main
commit=$(git rev-parse --verify 'FETCH_HEAD^{commit}')
git cat-file -e "$commit:.github/workflows/release.yml" || die 'origin/main does not contain the release workflow.'

printf 'Push %s for origin/main (%s) to create a draft release? [y/N] ' "$tag" "$commit"
IFS= read -r answer || exit 1
case "$answer" in
    y|Y|yes|YES) ;;
    *) printf 'Aborted.\n'; exit 1 ;;
esac

git tag -a -m "Release $tag" "$tag" "$commit"
if ! git push --no-follow-tags origin "$ref:$ref"; then
    die "Push failed; local tag $tag remains. Check the remote before retrying."
fi
printf 'Pushed %s. GitHub Actions will build the draft release.\n' "$tag"
