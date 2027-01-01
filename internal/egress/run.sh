#!/bin/sh
# CuliBox starts a Linux box's command through this file (#491). It starts the
# program that leads to CuliBox's egress proxy (fwd.js) and becomes the command.
# Only /bin/sh, /bin/sleep and the image's node, each by its full path.
if [ "$1" = --keep ]; then
  while :; do
    @NODE@ @DIR@/fwd.js serve
    [ $? -eq 98 ] && exit 0
    /bin/sleep 0.2
  done
fi
@NODE@ @DIR@/fwd.js start </dev/null >/dev/null 2>&1
exec "$@"
