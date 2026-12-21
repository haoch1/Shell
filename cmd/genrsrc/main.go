// Generates a crisp Apple-style minimalist Shell.ico and embeds icon, manifest, and version info
// into rsrc_windows_amd64.syso in pure Go (no MSVC rc.exe / cvtres.exe required).
package main

import (
	"bytes"
	"encoding/binary"
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"log"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/haoch1/Shell/frontend"
	"github.com/tc-hib/winres"
	"github.com/tc-hib/winres/version"
)

func main() {
	verStr := flag.String("version", frontend.Version(), "Application version from frontend/package.json")
	outSyso := flag.String("out", "rsrc_windows_amd64.syso", "Output COFF .syso file")
	icoPath := flag.String("ico", "packaging/windows/Shell.ico", "Output multi-size ICO file")
	manifestPath := flag.String("manifest", "packaging/windows/Shell.manifest", "Windows manifest XML")
	flag.Parse()
	*verStr = strings.TrimPrefix(strings.TrimSpace(*verStr), "v")
	fv, err := parseVersion4(*verStr)
	if err != nil {
		log.Fatal(err)
	}

	// 1. Render crisp macOS-style dark squircle icon with ">_" glyph as BestCompression PNG frames.
	sizes := []int{256, 128, 64, 48, 32, 16}
	frames := make([][]byte, 0, len(sizes))
	pngEnc := &png.Encoder{CompressionLevel: png.BestCompression}
	for _, sz := range sizes {
		var buf bytes.Buffer
		if err := pngEnc.Encode(&buf, renderAppleShellIcon(sz)); err != nil {
			log.Fatalf("encode png %d: %v", sz, err)
		}
		frames = append(frames, buf.Bytes())
	}

	icoBytes := buildICO(sizes, frames)
	if err := os.MkdirAll(filepath.Dir(*icoPath), 0755); err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile(*icoPath, icoBytes, 0644); err != nil {
		log.Fatalf("write ico: %v", err)
	}

	// 2. Build Windows ResourceSet using pure-Go tc-hib/winres.
	rs := &winres.ResourceSet{}
	icon, err := winres.LoadICO(bytes.NewReader(icoBytes))
	if err != nil {
		log.Fatalf("load ico for winres: %v", err)
	}
	if err := rs.SetIcon(winres.ID(1), icon); err != nil {
		log.Fatalf("set icon id 1: %v", err)
	}
	// Wails v2 registers its window class with MAKEINTRESOURCE(3) (IDI_ICON = 3).
	// Share the exact RT_ICON entries by copying only the tiny RT_GROUP_ICON directory from ID(1) to ID(3).
	var grpLang uint16
	var grpData []byte
	rs.WalkType(winres.RT_GROUP_ICON, func(resID winres.Identifier, langID uint16, data []byte) bool {
		if resID == winres.ID(1) {
			grpLang = langID
			grpData = append([]byte(nil), data...)
			return false
		}
		return true
	})
	if len(grpData) == 0 {
		log.Fatal("missing RT_GROUP_ICON ID 1 after SetIcon")
	}
	if err := rs.Set(winres.RT_GROUP_ICON, winres.ID(3), grpLang, grpData); err != nil {
		log.Fatalf("set icon id 3: %v", err)
	}

	manifestBytes, err := os.ReadFile(*manifestPath)
	if err != nil {
		log.Fatalf("read manifest: %v", err)
	}
	numericVersion := fmt.Sprintf("%d.%d.%d.%d", fv[0], fv[1], fv[2], fv[3])
	manifestBytes = bytes.ReplaceAll(manifestBytes, []byte("@SHELL_FILE_VERSION@"), []byte(numericVersion))
	if err := rs.Set(winres.RT_MANIFEST, winres.ID(1), 0x0409, manifestBytes); err != nil {
		log.Fatalf("set manifest: %v", err)
	}

	vi := version.Info{FileVersion: fv, ProductVersion: fv}
	vi.Set(0x0409, version.FileDescription, "Shell — Minimalist SSH & SFTP Client")
	vi.Set(0x0409, version.ProductName, "Shell")
	vi.Set(0x0409, version.OriginalFilename, "Shell.exe")
	vi.Set(0x0409, version.InternalName, "Shell")
	vi.Set(0x0409, version.ProductVersion, *verStr)
	vi.Set(0x0409, version.FileVersion, *verStr)
	rs.SetVersionInfo(vi)

	out, err := os.Create(*outSyso)
	if err != nil {
		log.Fatalf("create syso: %v", err)
	}
	defer out.Close()
	if err := rs.WriteObject(out, winres.ArchAMD64); err != nil {
		log.Fatalf("write COFF object: %v", err)
	}
	fmt.Printf("Generated %s and %s (version %s)\n", *icoPath, *outSyso, *verStr)
}

func parseVersion4(v string) ([4]uint16, error) {
	var out [4]uint16
	core := v
	if idx := strings.IndexAny(v, "-+"); idx >= 0 {
		core = v[:idx]
	}
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return out, fmt.Errorf("expected major.minor.patch for Windows resources, got %q", v)
	}
	for i, part := range parts {
		n, err := strconv.ParseUint(part, 10, 16)
		if err != nil || strconv.FormatUint(n, 10) != part {
			return out, fmt.Errorf("invalid Windows resource version component %q", part)
		}
		out[i] = uint16(n)
	}
	return out, nil
}

func buildICO(sizes []int, frames [][]byte) []byte {
	var buf bytes.Buffer
	_ = binary.Write(&buf, binary.LittleEndian, [3]uint16{0, 1, uint16(len(frames))})
	offset := uint32(6 + 16*len(frames))
	for i, sz := range sizes {
		var w, h uint8
		if sz < 256 {
			w, h = uint8(sz), uint8(sz)
		}
		buf.Write([]byte{w, h, 0, 0})
		_ = binary.Write(&buf, binary.LittleEndian, uint16(1))
		_ = binary.Write(&buf, binary.LittleEndian, uint16(32))
		_ = binary.Write(&buf, binary.LittleEndian, uint32(len(frames[i])))
		_ = binary.Write(&buf, binary.LittleEndian, offset)
		offset += uint32(len(frames[i]))
	}
	for _, f := range frames {
		buf.Write(f)
	}
	return buf.Bytes()
}

func renderAppleShellIcon(size int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	const ss = 4
	invSS, fSize := 1.0/float64(ss), float64(size)
	for y := range size {
		for x := range size {
			var rSum, gSum, bSum, aSum float64
			for sy := range ss {
				for sx := range ss {
					r, g, b, a := sampleIcon((float64(x)+(float64(sx)+0.5)*invSS)/fSize, (float64(y)+(float64(sy)+0.5)*invSS)/fSize)
					rSum += r * a
					gSum += g * a
					bSum += b * a
					aSum += a
				}
			}
			if a := aSum / float64(ss*ss); a > 0.0001 {
				img.SetNRGBA(x, y, color.NRGBA{
					R: clampByte((rSum / aSum) * 255), G: clampByte((gSum / aSum) * 255),
					B: clampByte((bSum / aSum) * 255), A: clampByte(a * 255),
				})
			}
		}
	}
	return img
}

func sampleIcon(u, v float64) (r, g, b, a float64) {
	nx, ny := math.Abs(u-0.5)/0.44, math.Abs(v-0.5)/0.44
	d := math.Pow(math.Pow(nx, 5.0)+math.Pow(ny, 5.0), 0.2)
	if d > 1.0 {
		return 0, 0, 0, 0
	}
	t := math.Max(0, math.Min(1, (v-0.06)/0.88))
	r, g, b = lerp(0.176, 0.078, t), lerp(0.196, 0.090, t), lerp(0.243, 0.122, t)
	if v < 0.46 {
		if sheen := (1.0 - (v-0.06)/0.40) * 0.065; sheen > 0 {
			r, g, b = math.Min(1, r+sheen), math.Min(1, g+sheen), math.Min(1, b+sheen*1.12)
		}
	}
	if d > 0.935 {
		rim := 0.34 * math.Pow((d-0.935)/0.065, 0.6) * (1.0 - t*0.35)
		r, g, b = math.Min(1, r+rim), math.Min(1, g+rim*1.03), math.Min(1, b+rim*1.12)
	}
	const stroke = 0.042
	if math.Min(distSeg(u, v, 0.27, 0.36, 0.45, 0.50), distSeg(u, v, 0.27, 0.64, 0.45, 0.50)) <= stroke {
		return 1, 1, 1, 1
	}
	if distSeg(u, v, 0.53, 0.64, 0.72, 0.64) <= stroke*0.95 {
		return 0.231, 0.510, 0.965, 1
	}
	return r, g, b, 1
}

func distSeg(px, py, ax, ay, bx, by float64) float64 {
	dx, dy := bx-ax, by-ay
	l2 := dx*dx + dy*dy
	if l2 == 0 {
		return math.Hypot(px-ax, py-ay)
	}
	t := math.Max(0, math.Min(1, ((px-ax)*dx+(py-ay)*dy)/l2))
	return math.Hypot(px-(ax+t*dx), py-(ay+t*dy))
}

func lerp(a, b, t float64) float64 { return a + (b-a)*t }
func clampByte(v float64) uint8    { return uint8(math.Round(math.Max(0, math.Min(255, v)))) }
