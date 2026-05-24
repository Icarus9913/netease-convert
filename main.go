package main

import (
	"bytes"
	"crypto/aes"
	"encoding/base64"
	"encoding/binary"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	id3 "github.com/bogem/id3v2/v2"
	"github.com/go-flac/flacpicture"
	"github.com/go-flac/flacvorbis"
	flac "github.com/go-flac/go-flac"
	"github.com/tidwall/gjson"
)

var (
	coreKey   = []byte{0x68, 0x7A, 0x48, 0x52, 0x41, 0x6D, 0x73, 0x6F, 0x35, 0x6B, 0x49, 0x6E, 0x62, 0x61, 0x78, 0x57}
	modifyKey = []byte{0x23, 0x31, 0x34, 0x6C, 0x6A, 0x6B, 0x5F, 0x21, 0x5C, 0x5D, 0x26, 0x30, 0x55, 0x3C, 0x27, 0x28}
	pngMagic  = []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A}
)

func aesEcbDecrypt(key, src []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	dst := make([]byte, 0, len(src))
	tmp := make([]byte, aes.BlockSize)
	for i := 0; i < len(src); i += aes.BlockSize {
		block.Decrypt(tmp, src[i:i+aes.BlockSize])
		if i == len(src)-aes.BlockSize {
			pad := int(tmp[len(tmp)-1])
			if pad > aes.BlockSize {
				pad = 0
			}
			dst = append(dst, tmp[:aes.BlockSize-pad]...)
		} else {
			dst = append(dst, tmp...)
		}
	}
	return dst, nil
}

type trackMeta struct {
	name, artist, album, picURL string
}

func parseMeta(j string) trackMeta {
	var m trackMeta
	m.name = gjson.Get(j, "musicName").String()
	m.album = gjson.Get(j, "album").String()
	m.picURL = gjson.Get(j, "albumPic").String()
	var parts []string
	for _, a := range gjson.Get(j, "artist").Array() {
		parts = append(parts, a.Array()[0].String())
	}
	m.artist = strings.Join(parts, " / ")
	return m
}

func convert(src, outDir string) error {
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()

	// validate magic header "NETCMADF"
	hdr := make([]byte, 8)
	if _, err := io.ReadFull(f, hdr); err != nil {
		return fmt.Errorf("read header: %w", err)
	}
	if binary.LittleEndian.Uint32(hdr[:4]) != 0x4E455443 ||
		binary.LittleEndian.Uint32(hdr[4:]) != 0x4D414446 {
		return fmt.Errorf("not a NCM file")
	}
	f.Seek(2, io.SeekCurrent) // skip version

	// decrypt RC4 key
	var keyLen uint32
	binary.Read(f, binary.LittleEndian, &keyLen)
	keyData := make([]byte, keyLen)
	io.ReadFull(f, keyData)
	for i := range keyData {
		keyData[i] ^= 0x64
	}
	rc4Full, err := aesEcbDecrypt(coreKey, keyData)
	if err != nil {
		return fmt.Errorf("decrypt key: %w", err)
	}
	rc4Key := rc4Full[17:] // skip "neteasecloudmusic" prefix

	// build RC4-style keybox
	var box [256]byte
	for i := range box {
		box[i] = byte(i)
	}
	var last, offset uint8
	for i := 0; i < 256; i++ {
		sw := box[i]
		c := (sw + last + rc4Key[offset]) & 0xff
		offset++
		if int(offset) >= len(rc4Key) {
			offset = 0
		}
		box[i] = box[c]
		box[c] = sw
		last = c
	}

	// read and decrypt metadata
	var metaLen uint32
	binary.Read(f, binary.LittleEndian, &metaLen)
	var meta trackMeta
	if metaLen > 0 {
		raw := make([]byte, metaLen)
		io.ReadFull(f, raw)
		for i := range raw {
			raw[i] ^= 0x63
		}
		// strip "163 key(Don't modify):" prefix (22 bytes), base64 decode, AES decrypt
		if dec, err := base64.StdEncoding.DecodeString(string(raw[22:])); err == nil {
			if plain, err := aesEcbDecrypt(modifyKey, dec); err == nil {
				meta = parseMeta(string(plain[6:])) // strip "music:" prefix
			}
		}
	}

	// skip 5-byte gap, then read cover image
	f.Seek(5, io.SeekCurrent)
	var frameLen, dataLen uint32
	binary.Read(f, binary.LittleEndian, &frameLen)
	binary.Read(f, binary.LittleEndian, &dataLen)
	var imgData []byte
	if dataLen > 0 {
		imgData = make([]byte, dataLen)
		io.ReadFull(f, imgData)
	}
	f.Seek(int64(frameLen)-int64(dataLen), io.SeekCurrent)

	// fetch cover from remote if not embedded (NCM v3+)
	if len(imgData) == 0 && meta.picURL != "" {
		if resp, err := http.Get(meta.picURL); err == nil && resp.StatusCode == 200 {
			imgData, _ = io.ReadAll(resp.Body)
			resp.Body.Close()
		}
	}

	mimeType := "image/jpeg"
	if bytes.HasPrefix(imgData, pngMagic) {
		mimeType = "image/png"
	}

	// decrypt audio data, detect format from first bytes, write output file
	stem := strings.TrimSuffix(filepath.Base(src), filepath.Ext(src))
	if outDir == "" {
		outDir = filepath.Dir(src)
	}

	buf := make([]byte, 0x8000)
	var outPath string
	var outFile *os.File
	isMP3 := true

	for {
		n, readErr := f.Read(buf)
		if n > 0 {
			for i := 0; i < n; i++ {
				j := (i + 1) & 0xff
				buf[i] ^= box[(box[j]+box[(int(box[j])+j)&0xff])&0xff]
			}
			if outFile == nil {
				if buf[0] == 0x49 && buf[1] == 0x44 && buf[2] == 0x33 {
					outPath = filepath.Join(outDir, stem+".mp3")
					isMP3 = true
				} else {
					outPath = filepath.Join(outDir, stem+".flac")
					isMP3 = false
				}
				outFile, err = os.Create(outPath)
				if err != nil {
					return fmt.Errorf("create output: %w", err)
				}
			}
			outFile.Write(buf[:n])
		}
		if readErr != nil {
			break
		}
	}
	if outFile != nil {
		outFile.Close()
	}
	if outPath == "" {
		return fmt.Errorf("no audio data found")
	}

	// embed tags
	if isMP3 {
		tag, err := id3.Open(outPath, id3.Options{Parse: true})
		if err != nil {
			return err
		}
		defer tag.Close()
		tag.SetDefaultEncoding(id3.EncodingUTF8)
		tag.SetTitle(meta.name)
		tag.SetArtist(meta.artist)
		tag.SetAlbum(meta.album)
		if len(imgData) > 0 {
			tag.AddAttachedPicture(id3.PictureFrame{
				Encoding:    id3.EncodingUTF8,
				MimeType:    mimeType,
				PictureType: id3.PTFrontCover,
				Picture:     imgData,
			})
		}
		if err := tag.Save(); err != nil {
			return err
		}
	} else {
		af, err := flac.ParseFile(outPath)
		if err != nil {
			return err
		}
		if len(imgData) > 0 {
			pic, err := flacpicture.NewFromImageData(flacpicture.PictureTypeFrontCover, "", imgData, mimeType)
			if err == nil {
				pm := pic.Marshal()
				af.Meta = append(af.Meta, &pm)
			}
		}
		cmts := flacvorbis.New()
		cmts.Add(flacvorbis.FIELD_TITLE, meta.name)
		cmts.Add(flacvorbis.FIELD_ARTIST, meta.artist)
		cmts.Add(flacvorbis.FIELD_ALBUM, meta.album)
		cm := cmts.Marshal()
		af.Meta = append(af.Meta, &cm)
		if err := af.Save(outPath); err != nil {
			return err
		}
	}

	fmt.Printf("%s -> %s\n", src, outPath)
	return nil
}

func processDir(dir, output string, recursive bool) {
	if recursive {
		filepath.WalkDir(dir, func(p string, d os.DirEntry, _ error) error {
			if !d.IsDir() && strings.HasSuffix(p, ".ncm") {
				outDir := output
				if outDir == "" {
					outDir = filepath.Dir(p)
				}
				if err := convert(p, outDir); err != nil {
					fmt.Fprintf(os.Stderr, "error: %s: %v\n", p, err)
				}
			}
			return nil
		})
	} else {
		entries, err := os.ReadDir(dir)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error reading dir: %v\n", err)
			return
		}
		outDir := output
		if outDir == "" {
			outDir = dir
		}
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".ncm") {
				p := filepath.Join(dir, e.Name())
				if err := convert(p, outDir); err != nil {
					fmt.Fprintf(os.Stderr, "error: %s: %v\n", p, err)
				}
			}
		}
	}
}

func main() {
	dir := flag.String("d", "", "source directory containing .ncm files")
	output := flag.String("o", "", "output directory (default: same as input)")
	recursive := flag.Bool("r", false, "process directory recursively (requires -d)")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "Usage: ncm-convert [options] [file.ncm ...]")
		fmt.Fprintln(os.Stderr, "       ncm-convert -d <dir> [-r] [-o <output>]")
		flag.PrintDefaults()
	}
	flag.Parse()

	if flag.NArg() == 0 && *dir == "" {
		flag.Usage()
		os.Exit(1)
	}

	if *output != "" {
		if err := os.MkdirAll(*output, 0755); err != nil {
			fmt.Fprintf(os.Stderr, "error creating output dir: %v\n", err)
			os.Exit(1)
		}
	}

	if *dir != "" {
		processDir(*dir, *output, *recursive)
	}

	for _, p := range flag.Args() {
		if strings.HasSuffix(p, ".ncm") {
			if err := convert(p, *output); err != nil {
				fmt.Fprintf(os.Stderr, "error: %s: %v\n", p, err)
			}
		}
	}
}
