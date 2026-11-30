## demux
[![Status](https://github.com/gen2brain/demux/actions/workflows/test.yml/badge.svg)](https://github.com/gen2brain/demux/actions)
[![Go Reference](https://pkg.go.dev/badge/github.com/gen2brain/demux.svg)](https://pkg.go.dev/github.com/gen2brain/demux)

Container demuxers in pure Go: MP4, Matroska/WebM, AVI, FLV, IVF and MPEG program streams. No CGo, no dependencies.

### Usage

Each package indexes a file without reading its media data and lists every track, whatever its codec:

```go
f, err := mp4.Open(r, size) // or mkv.Open, avi.Open, flv.Open, ivf.Open, ps.Open

for s, err := range f.Video().Samples() {
    ...
}
```

A video track can be handed to a decoder that pulls samples and seeks on its own, such as `avc.NewVideo` in [h264](https://github.com/gen2brain/h264), `hevc.NewVideo` in [h265](https://github.com/gen2brain/h265) or `mpeg4.NewVideo` in [mpeg4](https://github.com/gen2brain/mpeg4).

### Supported

- MP4, M4V and MOV, progressive and fragmented, with edit lists
- Matroska and WebM, with lacing, header stripping and clusters of unknown size
- AVI, including OpenDML files larger than 1 GB
- FLV, including the Enhanced RTMP codecs, multitrack and timestamp extensions
- IVF, with key frames of VP8, VP9 and AV1
- MPEG-1 and MPEG-2 program streams, including DVD VOB

### License

MIT, see [LICENSE](LICENSE).
