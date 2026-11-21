#!/bin/sh
# Builds techo5-pryon for the Echo Dot 2nd gen (armv7, Android API 25: Fire OS 7.1.2's bionic).
#
# It links against the Dot's own libpryon.so and libz.so, which are Amazon's and not in this repo: copy them
# off the device first (from the Fire OS system partition, /system/lib/), into tools/pryon/lib/ (git-ignored).
#   tools/pryon/build.sh [out]
# NDK: $ANDROID_NDK_HOME, or the newest one under ~/Library/Android/sdk/ndk.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
out=${1:-$here/techo5-pryon}
ndk=${ANDROID_NDK_HOME:-$(ls -d "$HOME"/Library/Android/sdk/ndk/* 2>/dev/null | sort -V | tail -1)}
host=$(ls "$ndk/toolchains/llvm/prebuilt" | head -1)
cc="$ndk/toolchains/llvm/prebuilt/$host/bin/armv7a-linux-androideabi25-clang"
for lib in libpryon.so libz.so; do
	[ -f "$here/lib/$lib" ] || { echo "missing $here/lib/$lib: copy it from the Dot's /system/lib" >&2; exit 1; }
done
# The Dot's libraries were linked with flags lld does not know and depend on libraries that only exist on the
# device; they are resolved there, at run time, inside the chroot.
"$cc" -O2 -Wall -I"$here" "$here/techo5-pryon.c" -o "$out" -pie -fuse-ld=lld \
	-Wl,--allow-shlib-undefined -Wl,--unresolved-symbols=ignore-in-shared-libs -Wl,--pack-dyn-relocs=none \
	"$here/lib/libpryon.so" "$here/lib/libz.so"
echo "built $out"
