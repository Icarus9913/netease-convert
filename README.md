# netease-convert

Convert NetEase Cloud Music `.ncm` files to `.mp3` or `.flac`.

## Build

```sh
go build -o ncm-convert .
```

## Usage

**Convert specific files:**
```sh
ncm-convert file1.ncm file2.ncm
```

**Convert all `.ncm` files in a directory:**
```sh
ncm-convert -d /path/to/music
```

**Recursively convert a directory tree:**
```sh
ncm-convert -d /path/to/music -r
```

**Specify an output directory:**
```sh
ncm-convert -d /path/to/music -o /path/to/output
ncm-convert -o /tmp/out file1.ncm file2.ncm
```

## Options

| Flag | Description |
|------|-------------|
| `-d <dir>` | Source directory containing `.ncm` files |
| `-r` | Process directory recursively (requires `-d`) |
| `-o <dir>` | Output directory (default: same directory as input) |

## Notes

- The output format (`.mp3` or `.flac`) is detected automatically from the audio content.
- Song title, artist, album, and cover art are embedded into the output file.
- If the cover art is not embedded in the `.ncm` file (NetEase v3+), it is fetched from the network automatically.
