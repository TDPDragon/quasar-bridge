package main

import "testing"

// rowsLit — сколько строк экрана заняты цифрами.
func rowsLit(f Frame) int {
	n := 0
	for _, row := range f {
		for _, v := range row {
			if v > 100 {
				n++
				break
			}
		}
	}
	return n
}

func TestSizesFitAndGrow(t *testing.T) {
	want := map[string][3]int{faceClassic: {5, 7, 9}, faceBold: {7, 9, 12}}
	for face, heights := range want {
		for i, size := range []string{sizeSmall, sizeMedium, sizeLarge} {
			clk := clockOf(face)
			clk.Colon, clk.Size = colonSteady, size
			for _, h := range []int{0, 8, 12, 23} {
				c := renderCanvas(clk, at(h, 58, 0, 0))
				if c.clipped > 0 {
					t.Fatalf("%s %s at %d:58 is cut off", face, size, h)
				}
			}
			if got := rowsLit(Render(clk, at(20, 58, 0, 0))); got != heights[i] {
				t.Errorf("%s %s: %d rows, want %d", face, size, got, heights[i])
			}
		}
	}
	// Пустой размер — родной шрифт, как до появления выбора.
	for _, face := range []string{faceClassic, faceBold, faceDots, faceTall} {
		clk := clockOf(face)
		if Render(clk, at(12, 34, 0, 0)) != renderCanvas(clk, at(12, 34, 0, 0)).f || fontFor(face, "") != glyphFonts[face] {
			t.Fatalf("%s: empty size must keep the native font", face)
		}
	}
	// Размера нет у шрифта — родной.
	if fontFor(faceDots, sizeSmall) != fontDots || fontFor(faceTall, sizeLarge) != fontTall {
		t.Fatal("missing size must fall back to the native font")
	}
	dots := clockOf(faceDots)
	dots.Size = sizeLarge
	dots.Seconds = secBar
	if c := renderCanvas(dots, at(20, 58, 30, 0)); c.clipped > 0 {
		t.Fatal("large dots with seconds are cut off")
	}
	if _, warn, _ := parseRules([]byte(`{"version":1,"clock":{"size":"xl"}}`)); len(warn) != 1 {
		t.Fatalf("unknown size: %v", warn)
	}
	if r, warn, _ := parseRules([]byte(`{"version":1,"clock":{"face":"bold","size":"s"}}`)); len(warn) > 0 || r.Clock.Size != sizeSmall {
		t.Fatalf("size: %+v %v", r.Clock, warn)
	}
}
