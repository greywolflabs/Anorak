#!/bin/bash
# Hands files between the jobs of a run through TJ's NAS, an S3 store at NAS_S3_URL with the bucket anorak-ci, in place
# of GitHub's artifact storage, which is metered. Keys are <kind>/<yyyymmdd>/<name>, so a listing comes oldest first.
#   put <name> <dir>     packs <dir> as handoff/<today>/<name>.tar.zst and prints <key>@<sha256>, a job output
#   get <ref> <dir>      unpacks the put's <key>@<sha256> into <dir>, only when the download has that sha256
#   mark <name>          an empty tested/<today>/<name>
#   keep <name> <dir>    packs <dir> as kept/<today>/<name>.tar.zst, for a later run that knows only the name
#   fetch <name> <days> <dir>  unpacks the newest kept/<day>/<name>.tar.zst of the last <days> days into <dir>
#   has <name> <days>    whether tested/<day>/<name> is there for one of the last <days> days
#   prune <kind>=<days>  deletes the kind's objects older than that (the first 1000 of the kind's keys)
# Needs NAS_S3_URL, NAS_S3_KEY and NAS_S3_SECRET, plus curl, tar, zstd and python3.
set -euo pipefail
: "${NAS_S3_URL:?}" "${NAS_S3_KEY:?}" "${NAS_S3_SECRET:?}"

bucket=${NAS_S3_URL%/}/anorak-ci
empty=e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855 # sha256 of no body

s3() { # <path and query> <payload sha256> [curl args]: the credentials go in through a config, never the command line
  local path=$1 sha=$2
  shift 2
  local user="$NAS_S3_KEY:$NAS_S3_SECRET"
  user=${user//\\/\\\\}
  curl -fsS --retry 3 --aws-sigv4 aws:amz:us-east-1:s3 -K <(printf 'user = "%s"\n' "${user//\"/\\\"}") \
    -H "x-amz-content-sha256: $sha" "$@" "$bucket/$path"
}

name_ok() { [[ $1 =~ ^[A-Za-z0-9._-]+$ ]] || { echo "bad name: $1" >&2; exit 2; }; }

case ${1:-} in
put)
  name_ok "$2"
  key=handoff/$(date -u +%Y%m%d)/$2.tar.zst
  tmp=$(mktemp)
  trap 'rm -f "$tmp"' EXIT
  tar -C "$3" -cf - . | zstd -q -T0 >"$tmp"
  sha=$(sha256sum "$tmp" | cut -d' ' -f1)
  s3 "$key" "$sha" -T "$tmp" >/dev/null
  echo "$key@$sha"
  ;;
get)
  [[ $2 =~ ^(handoff/[0-9]{8}/[A-Za-z0-9._-]+\.tar\.zst)@([0-9a-f]{64})$ ]] || { echo "bad ref: $2" >&2; exit 2; }
  key=${BASH_REMATCH[1]} sha=${BASH_REMATCH[2]}
  tmp=$(mktemp)
  trap 'rm -f "$tmp"' EXIT
  s3 "$key" "$empty" -o "$tmp"
  echo "$sha  $tmp" | sha256sum -c --quiet # the job output names the files the build made, so nothing else is unpacked
  mkdir -p "$3"
  zstd -dcq "$tmp" | tar -C "$3" -xf -
  ;;
mark)
  name_ok "$2"
  s3 "tested/$(date -u +%Y%m%d)/$2" "$empty" -X PUT --data-binary '' >/dev/null
  ;;
keep)
  name_ok "$2"
  tmp=$(mktemp)
  trap 'rm -f "$tmp"' EXIT
  tar -C "$3" -cf - . | zstd -q -T0 >"$tmp"
  s3 "kept/$(date -u +%Y%m%d)/$2.tar.zst" "$(sha256sum "$tmp" | cut -d' ' -f1)" -T "$tmp" >/dev/null
  ;;
fetch)
  name_ok "$2"
  tmp=$(mktemp)
  trap 'rm -f "$tmp"' EXIT
  for ((d = 0; d < $3; d++)); do
    if s3 "kept/$(date -u -d "$d days ago" +%Y%m%d)/$2.tar.zst" "$empty" -o "$tmp" 2>/dev/null; then
      mkdir -p "$4"
      zstd -dcq "$tmp" | tar -C "$4" -xf -
      exit 0
    fi
  done
  exit 1
  ;;
has)
  name_ok "$2"
  for ((d = 0; d < $3; d++)); do
    s3 "tested/$(date -u -d "$d days ago" +%Y%m%d)/$2" "$empty" -I -o /dev/null 2>/dev/null && exit 0
  done
  exit 1
  ;;
prune)
  shift
  for arg; do
    kind=${arg%%=*} cutoff=$(date -u -d "${arg#*=} days ago" +%Y%m%d)
    [[ $kind =~ ^[a-z]+$ ]] || { echo "bad kind: $kind" >&2; exit 2; }
    # one listing per kind, oldest first, so one kind's many keys never hide another's
    s3 "?list-type=2&prefix=$kind" "$empty" | python3 -I -c '
import sys, xml.etree.ElementTree as ET
for key in ET.parse(sys.stdin).getroot().iter("{http://s3.amazonaws.com/doc/2006-03-01/}Key"):
    print(key.text)' | while IFS=/ read -r k day rest; do
      [[ $k == "$kind" && $day =~ ^[0-9]{8}$ && $day < "$cutoff" ]] || continue
      s3 "$k/$day/$rest" "$empty" -X DELETE >/dev/null
      echo "deleted $k/$day/$rest"
    done
  done
  ;;
*)
  sed -n '2,11p' "$0" >&2
  exit 2
  ;;
esac
