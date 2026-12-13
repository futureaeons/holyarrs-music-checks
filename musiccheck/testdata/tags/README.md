# Recording-tag fixtures

Synthetic half-second tones carrying a MusicBrainz recording id in their
Vorbis comments (`MUSICBRAINZ_TRACKID`, as Picard writes it), for the
recording-tag check's Opus and Ogg Vorbis cases. Nothing here comes from a
real library. Made once with ffmpeg; the tests need no ffmpeg:

    SRC="-f lavfi -i sine=frequency=440:sample_rate=12000:duration=0.5 -ac 1"
    META="-metadata MUSICBRAINZ_TRACKID=6f1b2a3c-0d4e-4f5a-8b6c-7d8e9f0a1b2c -metadata TRACKNUMBER=1"
    ffmpeg $SRC -c:a libopus -b:a 24k $META rec.opus
    ffmpeg $SRC -c:a libvorbis -q:a 0 $META rec.ogg

FLAC, MP3 (ID3 UFID) and M4A (iTunes freeform atom) cases are built in the
tests themselves (`tagcheck_test.go`), in the layouts Picard writes.
