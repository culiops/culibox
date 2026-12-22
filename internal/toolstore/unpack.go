package toolstore

// unpackTooBigExit is the script's exit code when what it unpacks passes
// CULIBOX_TOOL_MAX_KB: the refusal CodeTooBigUnpacked. Any other code but 0 is a
// failed unpack, with its reason on stderr.
const unpackTooBigExit = 90

// unpackScript runs in the install container as `sh -c`: it takes a downloaded
// file on stdin and writes the unpacked tool to stdout as a tar of one folder,
// files/. Everything it is told comes in by name, never inside this text:
//
//	CULIBOX_TOOL_DIR      the work folder, which it makes
//	CULIBOX_TOOL_MAX_KB   how much the unpacked tool may take on the disk
//	CULIBOX_TOOL_SHA256   the file's fingerprint
//	CULIBOX_TOOL_FORMAT   tar.gz, tar.xz, zip or bare (the file is the program)
//	CULIBOX_TOOL_STRIP    leading folders to drop, tar formats only
//	CULIBOX_TOOL_EXCLUDE  folders not to unpack, one per line, as the archive
//	                      names them before the strip, tar formats only
//	CULIBOX_TOOL_PROGRAM  for bare: the program's path in files/
//
// It is not what keeps a bad archive out: the container holds nothing worth
// reaching, and Import judges every entry of the stream. The one thing it must do
// itself is stop an archive that fills the disk, because the volume has no limit
// and Import only sees a tool that is already unpacked.
const unpackScript = `set -eu
umask 022
dir=$CULIBOX_TOOL_DIR

fail() { echo "$1" >&2; exit 1; }

mkdir "$dir"
cat > "$dir/.dl"
printf '%s  %s\n' "$CULIBOX_TOOL_SHA256" "$dir/.dl" | sha256sum -c >&2 || fail "the file does not match its fingerprint"

case $CULIBOX_TOOL_FORMAT in
tar.gz | tar.xz) ;;
zip | bare)
	[ "$CULIBOX_TOOL_STRIP" = 0 ] && [ -z "$CULIBOX_TOOL_EXCLUDE" ] || fail "only a tar can lose folders"
	;;
*) fail "unknown format" ;;
esac
[ "$CULIBOX_TOOL_FORMAT" != bare ] || [ -n "${CULIBOX_TOOL_PROGRAM:-}" ] || fail "a bare program needs a name"

# The names are taken as they are: anchored, so only the archive's own top level
# matches, and without wildcards.
set -- --anchored --no-wildcards
while IFS= read -r folder; do
	[ -z "$folder" ] || set -- "$@" "--exclude=$folder"
done <<END
$CULIBOX_TOOL_EXCLUDE
END

# Runs in the background. The exec makes $! the unpacker itself, so a kill hits it.
# The file limit (in 512-byte blocks) is just over the whole limit: a single file
# that reaches it is seen as too big by the look after it.
unpack() {
	ulimit -f $((CULIBOX_TOOL_MAX_KB * 2 + 2))
	case $CULIBOX_TOOL_FORMAT in
	tar.gz) exec tar --no-same-owner --no-same-permissions --strip-components="$CULIBOX_TOOL_STRIP" "$@" -C "$dir/files" -xzf "$dir/.dl" ;;
	tar.xz) exec tar --no-same-owner --no-same-permissions --strip-components="$CULIBOX_TOOL_STRIP" "$@" -C "$dir/files" -xJf "$dir/.dl" ;;
	zip) exec unzip -q "$dir/.dl" -d "$dir/files" ;;
	bare) exec install -D -m 0755 "$dir/.dl" "$dir/files/$CULIBOX_TOOL_PROGRAM" ;;
	esac
}

# The download lies in the same folder and is not part of the tool. A folder the
# archive made unreadable would hide what is in it from du, so it is opened first.
size() { du -sk "$dir" 2>/dev/null | cut -f1; }
stop_if_too_big() {
	find "$dir/files" -type d ! -perm -0700 -exec chmod u+rwx {} \; 2>/dev/null || true
	used=$(size)
	[ "${used:-$((limit + 1))}" -gt "$limit" ] || return 0
	kill -KILL "$pid" 2>/dev/null || true
	echo "the tool is too large when unpacked" >&2
	exit 90
}

mkdir "$dir/files"
limit=$(($(size) + CULIBOX_TOOL_MAX_KB))
unpack "$@" </dev/null >&2 &
pid=$!
while kill -0 "$pid" 2>/dev/null; do
	stop_if_too_big
	sleep 1
done
status=0
wait "$pid" || status=$?
stop_if_too_big
[ "$status" = 0 ] || fail "the file could not be unpacked"

rm "$dir/.dl"
exec tar -C "$dir" -cf - files
`
