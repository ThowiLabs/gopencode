package tui

import (
	"fmt"
	"strconv"
	"strings"
)

// cell is one terminal cell: a rune plus its colours, bold flag,
// italic flag, underline flag and strikethrough flag. Used to
// overlay dialogs and
// popups onto the base view: the base view is built as styled
// strings, parsed back into cells, the overlay cells replace a
// rectangle, and the result is re-emitted as ANSI. This keeps the
// base content visible around the overlay (e.g. the composer
// peeking out on both sides of a dialog).
type cell struct {
	ch        rune
	fg        rgb
	bg        rgb
	bold      bool
	italic    bool
	underline bool
	strike    bool
}

// rgb is a 24-bit colour; hasColor false means "default".
type rgb struct {
	r, g, b  int
	hasColor bool
}

func rgbOf(r, g, b int) rgb { return rgb{r: r, g: g, b: b, hasColor: true} }

var defaultFG = rgbOf(228, 228, 231)
var defaultBG = rgbOf(15, 15, 18)

func color256(n int) rgb {
	if n < 16 {
		base := [16][3]int{
			{0, 0, 0}, {128, 0, 0}, {0, 128, 0}, {128, 128, 0},
			{0, 0, 128}, {128, 0, 128}, {0, 128, 128}, {192, 192, 192},
			{128, 128, 128}, {255, 0, 0}, {0, 255, 0}, {255, 255, 0},
			{0, 0, 255}, {255, 0, 255}, {0, 255, 255}, {255, 255, 255},
		}
		c := base[n]
		return rgbOf(c[0], c[1], c[2])
	}
	if n >= 232 {
		v := 8 + (n-232)*10
		return rgbOf(v, v, v)
	}
	n -= 16
	r, g, b := (n/36)%6, (n/6)%6, n%6
	conv := func(x int) int {
		if x == 0 {
			return 0
		}
		return 55 + 40*x
	}
	return rgbOf(conv(r), conv(g), conv(b))
}

// parseLine splits an ANSI-styled line into cells. It understands
// the SGR sequences lipgloss emits (bold, italic, underline,
// 38;2/48;2 truecolour, 38;5/48;5 256-colour, 39/49 defaults).
func parseLine(s string) []cell {
	var out []cell
	fg, bg := defaultFG, defaultBG
	bold := false
	italic := false
	underline := false
	strike := false
	i := 0
	for i < len(s) {
		if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '[' {
			j := i + 2
			for j < len(s) && s[j] != 'm' && s[j] != 'H' && s[j] != 'K' && s[j] != 'J' {
				j++
			}
			if j < len(s) && s[j] == 'm' {
				params := s[i+2 : j]
				if params == "" {
					fg, bg, bold = defaultFG, defaultBG, false
					italic = false
					underline = false
					strike = false
				} else {
					parts := strings.Split(params, ";")
					nums := make([]int, len(parts))
					for k, p := range parts {
						nums[k], _ = strconv.Atoi(p)
					}
					for k := 0; k < len(nums); k++ {
						p := nums[k]
						switch {
						case p == 0:
							fg, bg, bold = defaultFG, defaultBG, false
							italic = false
							underline = false
							strike = false
						case p == 1:
							bold = true
						case p == 3:
							italic = true
						case p == 4:
							underline = true
						case p == 9:
							strike = true
						case p == 29:
							strike = false
						case p == 23:
							italic = false
						case p == 24:
							underline = false
						case p == 39:
							fg = defaultFG
						case p == 49:
							bg = defaultBG
						case p >= 30 && p <= 37:
							fg = color256(p - 30)
						case p >= 40 && p <= 47:
							bg = color256(p - 40)
						case p == 38 && k+4 < len(nums) && nums[k+1] == 2:
							fg = rgbOf(nums[k+2], nums[k+3], nums[k+4])
							k += 4
						case p == 48 && k+4 < len(nums) && nums[k+1] == 2:
							bg = rgbOf(nums[k+2], nums[k+3], nums[k+4])
							k += 4
						case p == 38 && k+2 < len(nums) && nums[k+1] == 5:
							fg = color256(nums[k+2])
							k += 2
						case p == 48 && k+2 < len(nums) && nums[k+1] == 5:
							bg = color256(nums[k+2])
							k += 2
						}
					}
				}
				i = j + 1
				continue
			}
		}
		// One rune (may be multibyte).
		r, size := rune(s[i]), 1
		if s[i] >= 0x80 {
			rr := []rune(s[i:])
			if len(rr) > 0 {
				r = rr[0]
				size = len(string(r))
			}
		}
		out = append(out, cell{ch: r, fg: fg, bg: bg, bold: bold, italic: italic, underline: underline, strike: strike})
		i += size
	}
	return out
}

// renderCells emits cells back as ANSI, merging runs with equal style.
func renderCells(cells []cell) string {
	var b strings.Builder
	fg, bg := defaultFG, defaultBG
	bold := false
	italic := false
	underline := false
	strike := false
	needReset := false
	for _, c := range cells {
		if c.fg != fg || c.bg != bg || c.bold != bold || c.italic != italic || c.underline != underline || c.strike != strike || needReset {
			var parts []string
			if c.fg != fg || c.bg != bg || c.bold != bold || c.italic != italic || c.underline != underline || c.strike != strike {
				if (c.bold != bold && !c.bold) || (c.italic != italic && !c.italic) || (c.underline != underline && !c.underline) || (c.strike != strike && !c.strike) {
					parts = append(parts, "0")
					fg, bg, bold, italic, underline = defaultFG, defaultBG, false, false, false
					strike = false
				}
				if c.bold && !bold {
					parts = append(parts, "1")
				}
				if c.italic && !italic {
					parts = append(parts, "3")
				}
				if c.underline && !underline {
					parts = append(parts, "4")
				}
				if c.strike && !strike {
					parts = append(parts, "9")
				}
				if c.fg != fg {
					if !c.fg.hasColor {
						parts = append(parts, "39")
					} else {
						parts = append(parts, fmt.Sprintf("38;2;%d;%d;%d", c.fg.r, c.fg.g, c.fg.b))
					}
				}
				if c.bg != bg {
					if !c.bg.hasColor {
						parts = append(parts, "49")
					} else {
						parts = append(parts, fmt.Sprintf("48;2;%d;%d;%d", c.bg.r, c.bg.g, c.bg.b))
					}
				}
			}
			if len(parts) > 0 {
				b.WriteString("\x1b[" + strings.Join(parts, ";") + "m")
			}
			fg, bg, bold, italic, underline, strike = c.fg, c.bg, c.bold, c.italic, c.underline, c.strike
			needReset = false
		}
		b.WriteRune(c.ch)
	}
	if fg != defaultFG || bg != defaultBG || bold || italic || underline || strike {
		b.WriteString("\x1b[0m")
	}
	return b.String()
}

// dimCells applies ocd's dialog backdrop dim to a row of cells
// (crates/oc-tui/src/ui/text.rs dim, called from ui/dialog.rs
// render with alpha 150): every colour is multiplied by
// (1 - 150/255) = 105/255, rounded half away from zero (Rust's
// f64::round). A default colour falls back to the base background
// (#080808) for both fg and bg, which dims to (3,3,3); ocd's own
// fg fallback is (238,238,238), but the only cells with a default
// fg in the base view are spaces, whose fg is invisible, so the
// base background is the right fallback here. Bold is preserved.
func dimCells(cells []cell) []cell {
	dim := func(v int) int {
		return int(float64(v)*105.0/255.0 + 0.5)
	}
	dimRGB := func(c rgb) rgb {
		if !c.hasColor {
			return rgbOf(3, 3, 3)
		}
		if c == defaultFG || c == defaultBG || c == rgbOf(8, 8, 8) {
			return rgbOf(3, 3, 3)
		}
		return rgbOf(dim(c.r), dim(c.g), dim(c.b))
	}
	out := make([]cell, len(cells))
	for i, c := range cells {
		c.fg = dimRGB(c.fg)
		c.bg = dimRGB(c.bg)
		out[i] = c
	}
	return out
}

// dimRows dims every row of the base view (the backdrop behind an
// open dialog) and re-emits the rows as ANSI.
func dimRows(rows []string) []string {
	out := make([]string, len(rows))
	for i, row := range rows {
		out[i] = renderCells(dimCells(parseLine(row)))
	}
	return out
}
func overlayLine(base string, overlayCells []cell, x0 int) string {
	cells := parseLine(base)
	// Pad the base to the overlay's right edge with default cells.
	for len(cells) < x0+len(overlayCells) {
		cells = append(cells, cell{ch: ' ', fg: defaultFG, bg: defaultBG})
	}
	for i, c := range overlayCells {
		cells[x0+i] = c
	}
	return renderCells(cells)
}

// overlayRows splices overlay rows (each a styled string of exactly
// width cells) into base lines at (x0, y0). Lines outside the
// overlay are returned unchanged.
func overlayRows(base []string, overlay []string, x0, y0 int) []string {
	out := make([]string, len(base))
	copy(out, base)
	for i, row := range overlay {
		y := y0 + i
		if y < 0 || y >= len(out) {
			continue
		}
		out[y] = overlayLine(out[y], parseLine(row), x0)
	}
	return out
}
