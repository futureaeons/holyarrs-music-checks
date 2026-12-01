#!/usr/bin/env python3
"""Regenerate the golden corpus in this folder.

Needs ffmpeg (with libmp3lame, libvorbis, aac, alac, libopus). Run once and
commit the output; the Go tests read the files and need no ffmpeg.

    python3 gen.py

Every source is synthetic (a tone over quiet seeded noise), so nothing here
comes from a real library. Damage is seeded, so the files are reproducible
given the same ffmpeg build; the tests pin the expected verdicts, not bytes.
"""
import os
import random
import struct
import subprocess

HERE = os.path.dirname(os.path.abspath(__file__))
OUT = os.path.join(HERE, "golden")
SECONDS = 8
PREVIEW = 30

# Low-rate mono keeps the files small; the checkers don't care about rate.
# MP3 stays at 22.05 kHz (MPEG-2): 11.025 kHz would be MPEG-2.5, which
# go-mp3 can't decode (that case has its own file, clean.mpeg25.mp3).
SRC = ("-f lavfi -i sine=frequency=440:sample_rate={r}:duration={d} "
       "-f lavfi -i anoisesrc=color=pink:amplitude=0.02:seed=1:sample_rate={r}:duration={d} "
       "-filter_complex amix=inputs=2:normalize=0 -ac 1 -ar {r}")
RATE = {"mp3": 22050, "opus": 12000, "opus.ogg": 12000}  # libopus: 8/12/16/24/48 kHz

ENCODE = {
    "flac": "-c:a flac",
    "mp3": "-c:a libmp3lame -b:a 64k",          # CBR with a Xing/Info frame
    "ogg": "-c:a libvorbis -q:a 2",
    "m4a": "-c:a aac -b:a 64k",
    "frag.m4a": "-c:a aac -b:a 64k -movflags +empty_moov+default_base_moof -frag_duration 1000000",
    "alac.m4a": "-c:a alac",
    "opus": "-c:a libopus -b:a 48k",            # > 16 KiB even when halved
    "opus.ogg": "-c:a libopus -b:a 24k",        # Opus in a .ogg name: sniffed, not Vorbis
    "mpeg25.mp3": "-c:a libmp3lame -b:a 32k",  # 11.025 kHz: MPEG-2.5
}
DAMAGE = ["flac", "mp3", "ogg", "opus", "m4a", "frag.m4a"]


def ffmpeg(args, out):
    cmd = "ffmpeg -hide_banner -loglevel error -y " + args + " -map_metadata -1 -fflags +bitexact " + out
    subprocess.run(cmd, shell=True, check=True)


def boxes(data):
    off = 0
    while off + 8 <= len(data):
        size, typ = struct.unpack(">I4s", data[off:off + 8])
        if size == 1:
            size = struct.unpack(">Q", data[off + 8:off + 16])[0]
        elif size == 0:
            size = len(data) - off
        yield off, size, typ.decode("latin1")
        off += size


def drop_middle_fragment(data):
    bs = list(boxes(data))
    pairs = [i for i, (_, _, t) in enumerate(bs) if t == "moof" and i + 1 < len(bs) and bs[i + 1][2] == "mdat"]
    assert len(pairs) >= 3, f"need >= 3 fragments, got {len(pairs)}"
    i = pairs[len(pairs) // 2]
    start = bs[i][0]
    end = bs[i + 1][0] + bs[i + 1][1]
    return data[:start] + data[end:]


def ogg_pages(data):
    """(offset, length) of each Ogg page."""
    off, out = 0, []
    while off + 27 <= len(data):
        assert data[off:off + 4] == b"OggS", f"no page at {off}"
        nseg = data[off + 26]
        size = 27 + nseg + sum(data[off + 27:off + 27 + nseg])
        out.append((off, size))
        off += size
    return out


def drop_ogg_page(data, which):
    pages = ogg_pages(data)
    assert len(pages) >= 5, f"need >= 5 pages, got {len(pages)}"
    off, size = pages[len(pages) // 2 if which == "middle" else -1]
    return data[:off] + data[off + size:]


def damage(name, data):
    rnd = random.Random(f"musiccheck-{name}")
    n = len(data)
    out = {
        "trunc50": data[: n // 2],
        "trunc05": data[: n - max(1, n // 200)],
        "tail64k": data + bytes(rnd.getrandbits(8) for _ in range(64 * 1024)),
        "zero": b"",
    }
    b = bytearray(data)
    for k in range(3):  # three runs of 64 random bytes, spread over the middle
        at = int(n * (0.3 + 0.2 * k))
        b[at:at + 64] = bytes(rnd.getrandbits(8) for _ in range(64))
    out["rand3x64"] = bytes(b)
    b = bytearray(data)
    b[n // 2] ^= 0xFF
    out["flip1"] = bytes(b)
    if name == "frag.m4a":
        out["dropfrag"] = drop_middle_fragment(data)
    if name == "opus":
        out["droppage"] = drop_ogg_page(data, "middle")  # sequence gap
        out["dropeos"] = drop_ogg_page(data, "last")     # clean cut at a page boundary
    return out


def main():
    os.makedirs(OUT, exist_ok=True)
    for f in os.listdir(OUT):
        os.remove(os.path.join(OUT, f))
    for ext, enc in ENCODE.items():
        ffmpeg(SRC.format(d=SECONDS, r=RATE.get(ext, 11025)) + " " + enc, os.path.join(OUT, f"clean.{ext}"))
    ffmpeg(SRC.format(d=PREVIEW, r=22050) + " -c:a libmp3lame -b:a 32k", os.path.join(OUT, "preview30.mp3"))
    for ext in DAMAGE:
        data = open(os.path.join(OUT, f"clean.{ext}"), "rb").read()
        for kind, d in damage(ext, data).items():
            open(os.path.join(OUT, f"{kind}.{ext}"), "wb").write(d)
    total = sum(os.path.getsize(os.path.join(OUT, f)) for f in os.listdir(OUT))
    print(f"{len(os.listdir(OUT))} files, {total // 1024} KiB in {OUT}")


if __name__ == "__main__":
    main()
