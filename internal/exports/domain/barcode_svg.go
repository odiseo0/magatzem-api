package domain

import (
	"fmt"
	"strings"
)

// code128Patterns stores the 107 ISO/IEC 15417 Code 128 bar/space width encodings (6 widths each; Stop has 7).
var code128Patterns = [107]string{
	"212222", "222122", "222221", "121223", "121322", "131222", "122213", "122312", "132212", "221213",
	"221312", "231212", "112232", "122132", "122231", "113222", "123122", "123221", "223211", "221132",
	"221231", "213212", "223112", "312131", "311222", "321122", "321221", "312212", "322112", "322211",
	"212123", "212321", "232121", "111323", "131123", "131321", "112313", "132113", "132311", "211313",
	"231113", "231311", "112133", "112331", "132131", "113123", "113321", "133121", "313121", "211331",
	"231131", "213113", "213311", "213131", "311123", "311321", "331121", "312113", "312311", "332111",
	"314111", "221411", "431111", "111224", "111422", "121124", "121421", "141122", "141221", "112214",
	"112412", "122114", "122411", "142112", "142211", "241211", "221114", "413111", "241112", "134111",
	"111242", "121142", "121241", "114212", "124112", "124211", "411212", "421112", "421211", "212141",
	"214121", "412121", "111143", "111341", "131141", "114113", "114311", "411113", "411311", "113141",
	"114131", "311141", "411131", "211412", "211214", "211232", "2331112",
}

// GenerateCode128SVG renders a crisp inline SVG Code 128B barcode (valid for printable ASCII 32..126).
func GenerateCode128SVG(value string) (string, error) {
	if value == "" || len(value) > 80 {
		return "", fmt.Errorf("%w: barcode value length must be between 1 and 80", ErrValidation)
	}
	symbols := make([]int, 0, len(value)+3)
	const startB = 104
	const stop = 106
	symbols = append(symbols, startB)
	checksum := startB

	for i := 0; i < len(value); i++ {
		ch := value[i]
		if ch < 32 || ch > 126 {
			return "", fmt.Errorf("%w: barcode contains unsupported non-ASCII character", ErrValidation)
		}
		sym := int(ch - 32)
		symbols = append(symbols, sym)
		checksum += (i + 1) * sym
	}
	symbols = append(symbols, checksum%103, stop)

	const quietModules = 10
	const barHeight = 40
	x := quietModules
	var rects strings.Builder
	for _, sym := range symbols {
		pat := code128Patterns[sym]
		for i := 0; i < len(pat); i++ {
			w := int(pat[i] - '0')
			if i%2 == 0 {
				fmt.Fprintf(&rects, `<rect x="%d" y="0" width="%d" height="%d"/>`, x, w, barHeight)
			}
			x += w
		}
	}
	totalWidth := x + quietModules

	var sb strings.Builder
	fmt.Fprintf(&sb, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" preserveAspectRatio="none" shape-rendering="crispEdges">`, totalWidth, barHeight)
	fmt.Fprintf(&sb, `<rect width="%d" height="%d" fill="#ffffff"/>`, totalWidth, barHeight)
	sb.WriteString(`<g fill="#000000">`)
	sb.WriteString(rects.String())
	sb.WriteString(`</g></svg>`)
	return sb.String(), nil
}

// --- Pure Go ISO/IEC 18004 QR Code (Versions 1..10, Byte Mode, ECC Level M) ---

type qrVersionSpec struct {
	version       int
	size          int
	totalBytes    int
	dataBytes     int
	ecPerBlock    int
	g1Blocks      int
	g1DataBytes   int
	g2Blocks      int
	g2DataBytes   int
	alignCenters  []int
	remBits       int
	charCountBits int
}

var qrVersionsM = []qrVersionSpec{
	{1, 21, 26, 16, 10, 1, 16, 0, 0, nil, 0, 8},
	{2, 25, 44, 28, 16, 1, 28, 0, 0, []int{6, 18}, 7, 8},
	{3, 29, 70, 44, 26, 1, 44, 0, 0, []int{6, 22}, 7, 8},
	{4, 33, 100, 64, 18, 2, 32, 0, 0, []int{6, 26}, 7, 8},
	{5, 37, 134, 86, 24, 2, 43, 0, 0, []int{6, 30}, 7, 8},
	{6, 41, 172, 108, 16, 4, 27, 0, 0, []int{6, 34}, 7, 8},
	{7, 45, 196, 124, 18, 4, 31, 0, 0, []int{6, 22, 38}, 0, 8},
	{8, 49, 242, 154, 22, 2, 38, 2, 39, []int{6, 24, 42}, 0, 8},
	{9, 53, 292, 182, 22, 3, 36, 2, 37, []int{6, 26, 46}, 0, 8},
	{10, 57, 346, 216, 26, 4, 43, 1, 44, []int{6, 28, 50}, 0, 16},
}

var gfExp [512]byte
var gfLog [256]byte

func init() {
	x := 1
	for i := 0; i < 255; i++ {
		gfExp[i] = byte(x)
		gfExp[i+255] = byte(x)
		gfLog[x] = byte(i)
		x <<= 1
		if x&0x100 != 0 {
			x ^= 0x11d
		}
	}
}

func gfMul(a, b byte) byte {
	if a == 0 || b == 0 {
		return 0
	}
	return gfExp[int(gfLog[a])+int(gfLog[b])]
}

func rsGeneratorPoly(degree int) []byte {
	poly := []byte{1}
	for i := 0; i < degree; i++ {
		root := gfExp[i]
		next := make([]byte, len(poly)+1)
		for j, coef := range poly {
			next[j] ^= coef
			next[j+1] ^= gfMul(coef, root)
		}
		poly = next
	}
	return poly
}

func rsRemainder(data []byte, ecLen int) []byte {
	gen := rsGeneratorPoly(ecLen)
	msg := make([]byte, len(data)+ecLen)
	copy(msg, data)
	for i := 0; i < len(data); i++ {
		coef := msg[i]
		if coef == 0 {
			continue
		}
		for j := 0; j < len(gen); j++ {
			msg[i+j] ^= gfMul(gen[j], coef)
		}
	}
	return msg[len(data):]
}

// GenerateQRSVG renders an ISO/IEC 18004 Byte-mode ECC-M QR code as a crisp inline SVG.
func GenerateQRSVG(value string) (string, error) {
	raw := []byte(value)
	if len(raw) == 0 {
		return "", fmt.Errorf("%w: qr payload cannot be empty", ErrValidation)
	}

	var spec *qrVersionSpec
	for i := range qrVersionsM {
		cand := &qrVersionsM[i]
		bitLen := 4 + cand.charCountBits + len(raw)*8
		if bitLen <= cand.dataBytes*8 {
			spec = cand
			break
		}
	}
	if spec == nil {
		return "", fmt.Errorf("%w: qr payload exceeds version 10 capacity (%d bytes)", ErrValidation, len(raw))
	}

	bits := make([]byte, 0, spec.dataBytes*8)
	appendBits := func(val, count int) {
		for i := count - 1; i >= 0; i-- {
			bits = append(bits, byte((val>>i)&1))
		}
	}
	appendBits(0b0100, 4) // Byte mode
	appendBits(len(raw), spec.charCountBits)
	for _, b := range raw {
		appendBits(int(b), 8)
	}
	// Terminator up to 4 zeros.
	maxDataBits := spec.dataBytes * 8
	for i := 0; i < 4 && len(bits) < maxDataBits; i++ {
		bits = append(bits, 0)
	}
	for len(bits)%8 != 0 {
		bits = append(bits, 0)
	}
	padBytes := [2]byte{0xEC, 0x11}
	for p := 0; len(bits) < maxDataBits; p++ {
		appendBits(int(padBytes[p%2]), 8)
	}

	dataCW := make([]byte, spec.dataBytes)
	for i := 0; i < spec.dataBytes; i++ {
		var b byte
		for j := 0; j < 8; j++ {
			b = (b << 1) | bits[i*8+j]
		}
		dataCW[i] = b
	}

	// Split into blocks and compute Reed-Solomon EC codewords.
	totalBlocks := spec.g1Blocks + spec.g2Blocks
	dataBlocks := make([][]byte, totalBlocks)
	ecBlocks := make([][]byte, totalBlocks)
	offset := 0
	for i := 0; i < spec.g1Blocks; i++ {
		blk := dataCW[offset : offset+spec.g1DataBytes]
		dataBlocks[i] = blk
		ecBlocks[i] = rsRemainder(blk, spec.ecPerBlock)
		offset += spec.g1DataBytes
	}
	for i := 0; i < spec.g2Blocks; i++ {
		idx := spec.g1Blocks + i
		blk := dataCW[offset : offset+spec.g2DataBytes]
		dataBlocks[idx] = blk
		ecBlocks[idx] = rsRemainder(blk, spec.ecPerBlock)
		offset += spec.g2DataBytes
	}

	// Interleave data then EC codewords.
	stream := make([]byte, 0, spec.totalBytes)
	maxDataBlk := spec.g1DataBytes
	if spec.g2DataBytes > maxDataBlk {
		maxDataBlk = spec.g2DataBytes
	}
	for col := 0; col < maxDataBlk; col++ {
		for b := 0; b < totalBlocks; b++ {
			if col < len(dataBlocks[b]) {
				stream = append(stream, dataBlocks[b][col])
			}
		}
	}
	for col := 0; col < spec.ecPerBlock; col++ {
		for b := 0; b < totalBlocks; b++ {
			stream = append(stream, ecBlocks[b][col])
		}
	}

	n := spec.size
	modules := make([][]bool, n)
	reserved := make([][]bool, n)
	for i := 0; i < n; i++ {
		modules[i] = make([]bool, n)
		reserved[i] = make([]bool, n)
	}

	setFn := func(r, c int, dark bool) {
		if r >= 0 && r < n && c >= 0 && c < n {
			modules[r][c] = dark
			reserved[r][c] = true
		}
	}

	// Place 7x7 finder patterns + 1-module white separator.
	drawFinder := func(top, left int) {
		for dr := -1; dr <= 7; dr++ {
			for dc := -1; dc <= 7; dc++ {
				r, c := top+dr, left+dc
				if r < 0 || r >= n || c < 0 || c >= n {
					continue
				}
				dark := dr >= 0 && dr <= 6 && dc >= 0 && dc <= 6 &&
					(dr == 0 || dr == 6 || dc == 0 || dc == 6 || (dr >= 2 && dr <= 4 && dc >= 2 && dc <= 4))
				setFn(r, c, dark)
			}
		}
	}
	drawFinder(0, 0)
	drawFinder(0, n-7)
	drawFinder(n-7, 0)

	// Alignment patterns.
	for _, r := range spec.alignCenters {
		for _, c := range spec.alignCenters {
			if reserved[r][c] {
				continue
			}
			for dr := -2; dr <= 2; dr++ {
				for dc := -2; dc <= 2; dc++ {
					dark := dr == -2 || dr == 2 || dc == -2 || dc == 2 || (dr == 0 && dc == 0)
					setFn(r+dr, c+dc, dark)
				}
			}
		}
	}

	// Timing patterns + dark module.
	for i := 8; i < n-8; i++ {
		dark := i%2 == 0
		if !reserved[6][i] {
			setFn(6, i, dark)
		}
		if !reserved[i][6] {
			setFn(i, 6, dark)
		}
	}
	setFn(n-8, 8, true)

	// Reserve format info areas.
	for i := 0; i <= 8; i++ {
		if i != 6 {
			reserved[8][i] = true
			reserved[i][8] = true
		}
	}
	for i := 0; i < 8; i++ {
		reserved[8][n-1-i] = true
		if i < 7 {
			reserved[n-1-i][8] = true
		}
	}

	// Version info for versions >= 7 (18-bit BCH(18,6)).
	if spec.version >= 7 {
		vBits := encodeQRVersionBits(spec.version)
		for i := 0; i < 18; i++ {
			dark := (vBits>>i)&1 == 1
			r := i / 3
			c := n - 11 + (i % 3)
			setFn(r, c, dark)
			setFn(c, r, dark)
		}
	}

	// Place data + EC bits in zigzag upward/downward columns.
	totalCodeBits := len(stream)*8 + spec.remBits
	bitIdx := 0
	up := true
	for col := n - 1; col >= 1; col -= 2 {
		if col == 6 {
			col--
		}
		for step := 0; step < n; step++ {
			r := n - 1 - step
			if !up {
				r = step
			}
			for dx := 0; dx < 2; dx++ {
				c := col - dx
				if reserved[r][c] {
					continue
				}
				var bit bool
				if bitIdx < len(stream)*8 {
					bit = (stream[bitIdx/8]>>(7-(bitIdx%8)))&1 == 1
				}
				if bitIdx < totalCodeBits {
					modules[r][c] = bit
				}
				bitIdx++
			}
		}
		up = !up
	}

	// Evaluate all 8 standard masks and pick the lowest penalty.
	bestMask := 0
	bestPenalty := 1 << 30
	for mask := 0; mask < 8; mask++ {
		cand := cloneAndMaskQR(modules, reserved, mask)
		applyQRFormatInfo(cand, mask)
		if p := qrPenalty(cand); p < bestPenalty {
			bestPenalty = p
			bestMask = mask
		}
	}
	finalMat := cloneAndMaskQR(modules, reserved, bestMask)
	applyQRFormatInfo(finalMat, bestMask)

	const quiet = 4
	dim := n + 2*quiet
	var sb strings.Builder
	fmt.Fprintf(&sb, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" shape-rendering="crispEdges">`, dim, dim)
	fmt.Fprintf(&sb, `<rect width="%d" height="%d" fill="#ffffff"/>`, dim, dim)
	sb.WriteString(`<path fill="#000000" d="`)
	for r := 0; r < n; r++ {
		c := 0
		for c < n {
			if !finalMat[r][c] {
				c++
				continue
			}
			runStart := c
			for c < n && finalMat[r][c] {
				c++
			}
			runLen := c - runStart
			fmt.Fprintf(&sb, `M%d,%dh%dv1h-%dz`, runStart+quiet, r+quiet, runLen, runLen)
		}
	}
	sb.WriteString(`"/></svg>`)
	return sb.String(), nil
}

func cloneAndMaskQR(modules, reserved [][]bool, mask int) [][]bool {
	n := len(modules)
	out := make([][]bool, n)
	for r := 0; r < n; r++ {
		out[r] = make([]bool, n)
		for c := 0; c < n; c++ {
			v := modules[r][c]
			if !reserved[r][c] && qrMaskCondition(mask, r, c) {
				v = !v
			}
			out[r][c] = v
		}
	}
	return out
}

func qrMaskCondition(mask, r, c int) bool {
	switch mask {
	case 0:
		return (r+c)%2 == 0
	case 1:
		return r%2 == 0
	case 2:
		return c%3 == 0
	case 3:
		return (r+c)%3 == 0
	case 4:
		return (r/2+c/3)%2 == 0
	case 5:
		return (r*c)%2+(r*c)%3 == 0
	case 6:
		return ((r*c)%2+(r*c)%3)%2 == 0
	case 7:
		return ((r+c)%2+(r*c)%3)%2 == 0
	default:
		return false
	}
}

func applyQRFormatInfo(mat [][]bool, mask int) {
	// ECC Level M = 00 (2 bits), mask = 3 bits.
	// Source: ISO/IEC 18004 format information BCH(15,5) masked with 0x5412.
	data := (0b00 << 3) | (mask & 0x7)
	rem := data << 10
	for i := 14; i >= 10; i-- {
		if (rem>>i)&1 != 0 {
			rem ^= 0b10100110111 << (i - 10)
		}
	}
	bits := ((data << 10) | rem) ^ 0b101010000010010
	n := len(mat)
	for i := 0; i < 15; i++ {
		dark := (bits>>i)&1 == 1
		// Copy 1 (around top-left finder): LSB 0..5 -> (0..5, 8), 6 -> (7,8), 7 -> (8,8), 8 -> (8,7), 9..14 -> (8, 5..0).
		switch {
		case i < 6:
			mat[i][8] = dark
		case i == 6:
			mat[7][8] = dark
		case i == 7:
			mat[8][8] = dark
		case i == 8:
			mat[8][7] = dark
		default:
			mat[8][14-i] = dark
		}
		// Copy 2: LSB 0..7 -> (8, n-1..n-8); MSB 8..14 -> (n-7..n-1, 8).
		if i < 8 {
			mat[8][n-1-i] = dark
		} else {
			mat[n-15+i][8] = dark
		}
	}
}

func encodeQRVersionBits(version int) int {
	rem := version << 12
	for i := 17; i >= 12; i-- {
		if (rem>>i)&1 != 0 {
			rem ^= 0x1f25 << (i - 12)
		}
	}
	return (version << 12) | rem
}

func qrPenalty(mat [][]bool) int {
	n := len(mat)
	penalty := 0
	// Rule 1: 5+ consecutive same-color modules.
	for r := 0; r < n; r++ {
		runRow, runCol := 1, 1
		for c := 1; c < n; c++ {
			if mat[r][c] == mat[r][c-1] {
				runRow++
			} else {
				if runRow >= 5 {
					penalty += 3 + (runRow - 5)
				}
				runRow = 1
			}
			if mat[c][r] == mat[c-1][r] {
				runCol++
			} else {
				if runCol >= 5 {
					penalty += 3 + (runCol - 5)
				}
				runCol = 1
			}
		}
		if runRow >= 5 {
			penalty += 3 + (runRow - 5)
		}
		if runCol >= 5 {
			penalty += 3 + (runCol - 5)
		}
	}
	// Rule 2: 2x2 blocks.
	for r := 0; r < n-1; r++ {
		for c := 0; c < n-1; c++ {
			v := mat[r][c]
			if mat[r][c+1] == v && mat[r+1][c] == v && mat[r+1][c+1] == v {
				penalty += 3
			}
		}
	}
	return penalty
}
