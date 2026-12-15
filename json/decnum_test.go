package json

import (
	stdjson "encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"
)

func checkIntOracle[T ~int | ~int8 | ~int16 | ~int32 | ~int64 | ~uint | ~uint8 | ~uint16 | ~uint32 | ~uint64 | ~uintptr](t *testing.T, raw []byte) {
	t.Helper()
	var got, want T
	gerr := Unmarshal(raw, &got)
	werr := stdjson.Unmarshal(raw, &want)
	if (gerr == nil) != (werr == nil) {
		t.Fatalf("Unmarshal(%q) into %T: got err=%v, want err=%v", raw, got, gerr, werr)
	}
	if gerr == nil && got != want {
		t.Fatalf("Unmarshal(%q) into %T: got %v, want %v", raw, got, got, want)
	}
	// Also test struct field path (decode.go inlined d.intValue for int/int64)
	type box struct {
		V T `json:"v"`
	}
	doc := append(append([]byte(`{"v":`), raw...), '}')
	var gb, wb box
	gerr = Unmarshal(doc, &gb)
	werr = stdjson.Unmarshal(doc, &wb)
	if (gerr == nil) != (werr == nil) {
		t.Fatalf("Unmarshal(%q) into struct{%T}: got err=%v, want err=%v", doc, got, gerr, werr)
	}
	if gerr == nil && gb != wb {
		t.Fatalf("Unmarshal(%q) into struct{%T}: got %v, want %v", doc, got, gb.V, wb.V)
	}
	// Non-fused large struct path (size > 4096 bytes)
	type bigBox struct {
		V   T          `json:"v"`
		Pad [520]int64 `json:"-"`
	}
	var gbb, wbb bigBox
	gerr = Unmarshal(doc, &gbb)
	werr = stdjson.Unmarshal(doc, &wbb)
	if (gerr == nil) != (werr == nil) {
		t.Fatalf("Unmarshal(%q) into bigBox{%T}: got err=%v, want err=%v", doc, got, gerr, werr)
	}
	if gerr == nil && gbb.V != wbb.V {
		t.Fatalf("Unmarshal(%q) into bigBox{%T}: got %v, want %v", doc, got, gbb.V, wbb.V)
	}
}

func TestIntDecodeBoundaries(t *testing.T) {
	baseNums := []string{
		"0", "-0", "1", "-1", "5", "-5", "9", "-9",
		"10", "-10", "46", "-46", "99", "-99",
		"100", "-100", "127", "128", "-128", "-129", "255", "256", "999",
		"1000", "1024", "9999", "32767", "32768", "-32768", "-32769", "65535", "65536",
		"12345", "123456", "1234567", "9999999", "-9999999",
		"10000000", "12345678", "99999999", "-12345678", "-99999999",
		"100000000", "123456789", "999999999", "-123456789",
		"1741569952", "2147483647", "2147483648", "-2147483648", "-2147483649",
		"4294967295", "4294967296",
		"12345678901", "123456789012", "1234567890123", "12345678901234",
		"123456789012345", "999999999999999", "-999999999999999",
		"1000000000000000", "1234567890123456", "9999999999999999", "-1234567890123456",
		"1020304050607080", "9000000000000000",
		"10000000000000000", "12345678901234567", "99999999999999999", "-12345678901234567",
		"100000000000000000", "123456789012345678", "999999999999999999", "-999999999999999999",
		"1000000000000000000", "9223372036854775807", "9223372036854775808",
		"-9223372036854775808", "-9223372036854775809",
		"18446744073709551615", "18446744073709551616", "-18446744073709551616",
		"123456789012345678901234567890", "-123456789012345678901234567890",
		// Invalid and fractional
		"00", "01", "-00", "-01", "00000000", "01234567", "012345678", "-012345678",
		"-", "-a", "-abcdefgh", "-abcdefghijkl", "a", "abcdefgh", "+1", "+12345678",
		"0.0", "-0.0", "1.0", "1.5", "12345678.0", "1234567890123456.0",
		"0.", "1.", "12345678.", "1e2", "12345678e2", "12345678a", "1234567890123456a",
		"12\x80", "12345678\x80\xff\xba", "12/", "12:", "12345678/", "12345678:",
	}

	for _, num := range baseNums {
		for pad := 0; pad <= 9; pad++ {
			raw := []byte(num + strings.Repeat(" ", pad))
			checkIntOracle[int](t, raw)
			checkIntOracle[int8](t, raw)
			checkIntOracle[int16](t, raw)
			checkIntOracle[int32](t, raw)
			checkIntOracle[int64](t, raw)
			checkIntOracle[uint](t, raw)
			checkIntOracle[uint8](t, raw)
			checkIntOracle[uint16](t, raw)
			checkIntOracle[uint32](t, raw)
			checkIntOracle[uint64](t, raw)
			checkIntOracle[uintptr](t, raw)
		}
	}

	// Non-ASCII / high-byte UTF-8 right after integer in same 8-byte Load64 window.
	for _, num := range []string{"0", "1", "12", "123", "1234567", "12345678", "123456789", "1234567890123456", "123456789012345678"} {
		for _, suffix := range []string{`,"s":"😀"}`, `,"s":"€"}`, `,"s":"中文"}`, `,"s":"\u0000"}`} {
			doc := []byte(fmt.Sprintf(`{"v":%s%s`, num, suffix))
			type S struct {
				V int64  `json:"v"`
				S string `json:"s"`
			}
			var got, want S
			gerr := Unmarshal(doc, &got)
			werr := stdjson.Unmarshal(doc, &want)
			if (gerr == nil) != (werr == nil) || got != want {
				t.Fatalf("Unmarshal(%q): got (%+v, %v), want (%+v, %v)", doc, got, gerr, want, werr)
			}
		}
	}
}

func TestFloatAndAnyDecodeBoundaries(t *testing.T) {
	nums := []string{
		"0", "-0", "0.0", "-0.0", "0.5", "-0.5", "0e0", "0e5", "0E-5", "-0e5",
		"0.1", "0.1234567", "0.12345678", "0.123456789", "0.1234567890123456",
		"1", "-1", "5", "-5", "12", "123", "1234", "1234567", "-1234567",
		"1.5", "-1.5", "12.345", "1234567.5", "-1234567.89",
		"10000000", "12345678", "99999999", "-12345678",
		"12345678.5", "-12345678.5", "12345678.12345678", "12345678.123456789",
		"123456789", "123456789.5", "1741569952", "1741569952.125",
		"9007199254740991", "9007199254740992", "9007199254740993",
		"-9007199254740991", "-9007199254740992", "-9007199254740993",
		"12345678901234567", "123456789012345678", "1234567890123456789",
		"18446744073709551615", "18446744073709551616", "18446744073709551616.5",
		"999999999999999999999999999999", "123456789012345678901234567890.5",
		// Invalid
		"00", "01", "-00", "-01", "00.5", "-00.5", "00000000", "00000000.5", "012345678",
		"-", "-a", "-abcdefgh", "-abcdefghijkl", "a", "abcdefgh", "abcdefghijkl",
		".5", "-.5", "0.", "1.", "12345678.", "1e", "12345678e", "12345678e+",
		"12345678a", "12\x80\xff\xba", "12345678\x80\xff\xba",
	}

	for _, num := range nums {
		for pad := 0; pad <= 9; pad++ {
			raw := []byte(num + strings.Repeat(" ", pad))
			// float64
			var g64, w64 float64
			ge64, we64 := Unmarshal(raw, &g64), stdjson.Unmarshal(raw, &w64)
			if (ge64 == nil) != (we64 == nil) {
				t.Fatalf("float64(%q): got err=%v, want err=%v", raw, ge64, we64)
			}
			if ge64 == nil && math.Float64bits(g64) != math.Float64bits(w64) {
				t.Fatalf("float64(%q): got %v (%x), want %v (%x)", raw, g64, math.Float64bits(g64), w64, math.Float64bits(w64))
			}
			// float32
			var g32, w32 float32
			ge32, we32 := Unmarshal(raw, &g32), stdjson.Unmarshal(raw, &w32)
			if (ge32 == nil) != (we32 == nil) {
				t.Fatalf("float32(%q): got err=%v, want err=%v", raw, ge32, we32)
			}
			if ge32 == nil && math.Float32bits(g32) != math.Float32bits(w32) {
				t.Fatalf("float32(%q): got %v (%x), want %v (%x)", raw, g32, math.Float32bits(g32), w32, math.Float32bits(w32))
			}
			// any
			var ga, wa any
			gea, wea := Unmarshal(raw, &ga), stdjson.Unmarshal(raw, &wa)
			if (gea == nil) != (wea == nil) {
				t.Fatalf("any(%q): got err=%v, want err=%v", raw, gea, wea)
			}
			if gea == nil {
				gf, gok := ga.(float64)
				wf, wok := wa.(float64)
				if gok != wok || (gok && math.Float64bits(gf) != math.Float64bits(wf)) {
					t.Fatalf("any(%q): got %#v, want %#v", raw, ga, wa)
				}
			}
		}
	}
}
