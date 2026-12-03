#!/bin/sh
# Builds the libretro cores Alpine does not package (aarch64, musl, Alpine 3.24) in an arm64 Alpine
# container: VICE x64sc (Commodore 64) and Mupen64Plus-Next (Nintendo 64), from the pinned commits
# below. Needs Docker with arm64 (native on an arm64 machine, slow under emulation). Writes the cores,
# out/SOURCES (the commits) and each source as out/<name>-<commit>.tar.gz, which the release carries
# beside the cores (both are GPL).
set -eu
cd "$(dirname "$0")"
VICE_REPO=https://github.com/libretro/vice-libretro
VICE_REF=9dba3735d988a857a596cabcc0281ad20bcc90e4
N64_REPO=https://github.com/libretro/mupen64plus-libretro-nx
N64_REF=8623e490a8773fcb6c10f424cebbdb0ac44e88ea
mkdir -p out src
fetch() { # repo commit dir
	if [ "$(git -C "$3" rev-parse HEAD 2>/dev/null)" != "$2" ]; then
		rm -rf "$3" && git init -q "$3" && git -C "$3" fetch -q --depth 1 "$1" "$2" && git -C "$3" checkout -q FETCH_HEAD
	fi
}
fetch "$VICE_REPO" "$VICE_REF" src/vice
fetch "$N64_REPO" "$N64_REF" src/n64
echo "vice-libretro $VICE_REPO $VICE_REF" > out/SOURCES
echo "mupen64plus-libretro-nx $N64_REPO $N64_REF" >> out/SOURCES
git -C src/vice archive --prefix="vice-libretro-$VICE_REF/" -o "$PWD/out/vice-libretro-$VICE_REF.tar.gz" HEAD
git -C src/n64 archive --prefix="mupen64plus-libretro-nx-$N64_REF/" -o "$PWD/out/mupen64plus-libretro-nx-$N64_REF.tar.gz" HEAD
docker run --rm --platform linux/arm64 -v "$PWD/src:/src" -v "$PWD/out:/out" alpine:3.24 sh -euc '
	apk add --no-cache build-base git mesa-dev zlib-dev libpng-dev >/dev/null
	j=$(nproc)
	# musl declares strcasestr only with _GNU_SOURCE.
	cd /src/vice && CFLAGS=-D_GNU_SOURCE make EMUTYPE=x64sc -j$j >/tmp/vice.log 2>&1 || { tail -40 /tmp/vice.log; exit 1; }
	strip vice_x64sc_libretro.so && cp vice_x64sc_libretro.so /out/
	cd /src/n64 && make HAVE_THR_AL=1 -j$j >/tmp/n64.log 2>&1 || { tail -40 /tmp/n64.log; exit 1; }
	strip mupen64plus_next_libretro.so && cp mupen64plus_next_libretro.so /out/
	chown -R '"$(id -u):$(id -g)"' /out /src'
ls -l out
