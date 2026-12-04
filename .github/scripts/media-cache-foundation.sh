#!/usr/bin/env bash
set -euo pipefail

[[ ${GITHUB_ACTIONS:-} == true && ${RUNNER_ENVIRONMENT:-} == github-hosted ]] || {
  echo 'The native filesystem fixtures require a disposable GitHub-hosted runner.' >&2
  exit 1
}

echo "commit=$(git rev-parse HEAD) date=$(date -u +%FT%TZ) native=$(uname -sm) go=$(go version)"
scratch=$(mktemp -d /tmp/wa-cache-foundation.XXXXXX)
scratch=$(cd "$scratch" && pwd -P)
image="$scratch/cache.img"
root="$scratch/fs"
mounted=false
runner_uid=$(id -u)
runner_gid=$(id -g)
root_owns_scratch=false
unmount() {
  if [[ $(uname -s) == Darwin ]]; then
    hdiutil detach "$root" || return 1
  else
    sudo umount "$root" || return 1
  fi
  mounted=false
}
cleanup() {
  if "$mounted"; then unmount || return 1; fi
  if "$root_owns_scratch"; then sudo chown "$runner_uid:$runner_gid" "$scratch" || return 1; fi
  rm -rf -- "$scratch"
}
trap cleanup EXIT

mount_image() {
  mkdir -p "$root"
  if [[ $(uname -s) == Darwin ]]; then
    image="$scratch/cache.dmg"
    hdiutil create -size "${1}m" -fs APFS -volname CacheEvidence "$image"
    hdiutil attach -nobrowse -owners on -mountpoint "$root" "$image"
    mounted=true
    diskutil info "$root"
  else
    truncate -s "${1}M" "$image"
    mkfs.ext4 -q -F -m 0 "$image"
    sudo mount -o loop,nosuid,nodev "$image" "$root"
    mounted=true
    findmnt -n -o FSTYPE,SOURCE,OPTIONS --target "$root"
  fi
  sudo chown "$runner_uid:$runner_gid" "$root"
  sudo chmod 0755 "$root"
}

# Only the disposable image is writable by the fixture. Ancestors allow the
# unrelated UID to reach the public control, but not the private cache root.
chmod 0711 "$scratch"
mount_image 1024
mkdir "$root/tests"
chmod 0755 "$root/tests"
go test -c -o "$scratch/private.test" ./internal/private
go test -c -o "$scratch/media.test" ./internal/media
export WA_CACHE_TEST_PARENT="$root/tests"

results="$scratch/foundation.log"
for suite in private media; do
  TMPDIR="$root/tests" "$scratch/$suite.test" -test.count=1 -test.timeout=5m -test.v -test.run '^(TestCache|TestDownloadCache)'
done | tee "$results"
for name in TestCacheUnixLifecycle TestCacheUnixDirectoryRefusalPreservesPermissions TestCacheUnixRefusesUntrustedAncestor TestDownloadCacheJournalProcessReplay TestDownloadCacheJournalDeadlineHoldsSlot TestDownloadCacheWithPinnedWAL; do
  grep -q "^--- PASS: $name (" "$results"
done
if [[ $(uname -s) == Linux ]]; then
  grep -q '^--- PASS: TestCacheLinuxFilesystemRefusal (' "$results"
fi
for point in before-reserve reserved unmarked-row staged verified renamed committed recovery-removed recovery-committed; do
  grep -q "^[[:space:]]*--- PASS: TestDownloadCacheJournalProcessReplay/$point (" "$results"
done

# The privileged test is itself the cache owner. Its ancestors must also
# be trusted by that owner, not owned by the runner account.
root_owns_scratch=true
sudo chown 0 "$scratch" "$root" "$root/tests"
sudo env WA_CACHE_TEST_PARENT="$WA_CACHE_TEST_PARENT" "$scratch/private.test" -test.v -test.timeout=20s -test.run '^TestCacheUnixDeniesUnrelatedIdentity$' | tee "$results"
grep -q '^--- PASS: TestCacheUnixDeniesUnrelatedIdentity (' "$results"

# Keep Go's build scratch and SQLite on the original runner disk while only the
# bounded native allocation test touches the nearly full image.
unmount
sudo chown "$runner_uid:$runner_gid" "$scratch"
root_owns_scratch=false
rm -- "$image"
mount_image 256
free_kib() {
  df -Pk "$root" | awk 'NR == 2 && $4 ~ /^[0-9]+$/ {print $4; found=1} END {if (!found) exit 1}'
}
remaining=$(free_kib)
(( remaining > 24576 && remaining <= 262144 ))
dd if=/dev/zero of="$root/fill" bs=1024 count="$((remaining - 24576))"
# APFS metadata can consume more space than the initial df sample predicts.
# Leave room for it, then approach the test window in bounded increments.
for ((i = 0; i < 32; i++)); do
  sync
  remaining=$(free_kib)
  if (( remaining <= 12288 )); then break; fi
  dd if=/dev/zero of="$root/fill-$i" bs=1048576 count=1
done
sync
remaining=$(free_kib)
echo "disk-full fixture available=${remaining} KiB"
(( remaining >= 1024 && remaining < 16384 ))
WA_CACHE_DISKFULL_PARENT="$root" "$scratch/media.test" -test.count=1 -test.timeout=2m -test.v -test.run '^TestDownloadCacheRealDiskFull$' | tee "$results"
grep -q '^--- PASS: TestDownloadCacheRealDiskFull (' "$results"
