package main

import (
	"encoding/binary"
	"os"
	"testing"
)

// writeLenString writes a uint16-LE length prefix + UTF-16LE string,
// optionally followed by a NUL terminator, matching the on-disk encoding
// readLenString expects. hasNul must be false for the third of the three
// settings-block strings (LayerThickness) - confirmed empirically against a
// real file that only the first two are NUL-terminated. Getting this wrong
// silently shifts every field after it by one position (this exact bug shipped
// once already: the estimate came out ~4.5x too high against a real print).
func writeLenString(t *testing.T, f *os.File, s string, hasNul bool) {
	t.Helper()
	units := make([]uint16, len(s))
	for i, r := range s {
		units[i] = uint16(r)
	}
	if err := binary.Write(f, binary.LittleEndian, uint16(len(units)*2)); err != nil {
		t.Fatal(err)
	}
	if err := binary.Write(f, binary.LittleEndian, units); err != nil {
		t.Fatal(err)
	}
	if hasNul {
		if err := binary.Write(f, binary.LittleEndian, uint16(0)); err != nil {
			t.Fatal(err)
		}
	}
}

// buildTestFile writes a minimal synthetic file reproducing the exact real
// byte layout reverse-engineered from a genuine Halot One CL-60 .cxdlp file
// ("LM2596 Cover and friends notch.stl", 1252 layers) - locks in the format
// understanding as a regression test independent of any real file on disk.
func buildTestFile(t *testing.T) (*os.File, int64) {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "test-*.cxdlp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })

	// Header (big-endian)
	magic := "CXSW3DV2\x00"
	binary.Write(f, binary.BigEndian, uint32(len(magic)))
	f.WriteString(magic)
	binary.Write(f, binary.BigEndian, uint16(3)) // Version

	model := "CL-60\x00"
	binary.Write(f, binary.BigEndian, uint32(len(model)))
	f.WriteString(model)

	binary.Write(f, binary.BigEndian, uint16(1252)) // TotalLayers
	binary.Write(f, binary.BigEndian, uint16(1620)) // ResolutionX
	binary.Write(f, binary.BigEndian, uint16(2560)) // ResolutionY

	// Pad out to where the settings block starts in this synthetic file.
	pad := make([]byte, 100)
	f.Write(pad)

	slicerOffset, err := f.Seek(0, 1)
	if err != nil {
		t.Fatal(err)
	}

	// Settings block (little-endian)
	writeLenString(t, f, "81.000000", true)
	writeLenString(t, f, "128.000000", true)
	writeLenString(t, f, "0.050000", false)

	u16 := func(v uint16) { binary.Write(f, binary.LittleEndian, v) }
	u16(25)  // ExposureTime -> 2.5s
	u16(0)   // WaitTimeBeforeCure
	u16(35)  // BottomExposureTime -> 35s
	u16(5)   // BottomLayerCount
	u16(8)   // BottomLiftHeight
	u16(3)   // BottomLiftSpeed
	u16(8)   // LiftHeight
	u16(3)   // LiftSpeed
	u16(3)   // RetractSpeed
	u16(255) // BottomLightPWM
	u16(255) // LightPWM

	return f, slicerOffset
}

func TestReadTotalLayers(t *testing.T) {
	f, _ := buildTestFile(t)
	got, err := readTotalLayers(f)
	if err != nil {
		t.Fatalf("readTotalLayers: %v", err)
	}
	if got != 1252 {
		t.Errorf("TotalLayers = %d, want 1252", got)
	}
}

func TestReadSlicerInfo(t *testing.T) {
	f, offset := buildTestFile(t)
	info, err := readSlicerInfo(f, offset)
	if err != nil {
		t.Fatalf("readSlicerInfo: %v", err)
	}

	cases := []struct {
		name string
		got  float64
		want float64
	}{
		{"ExposureTime", info.ExposureTime, 2.5},
		{"BottomExposureTime", info.BottomExposureTime, 35},
		{"BottomLiftHeight", info.BottomLiftHeight, 8},
		{"BottomLiftSpeed", info.BottomLiftSpeed, 3},
		{"LiftHeight", info.LiftHeight, 8},
		{"LiftSpeed", info.LiftSpeed, 3},
		{"RetractSpeed", info.RetractSpeed, 3},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("%s = %v, want %v", c.name, c.got, c.want)
		}
	}
	if info.BottomLayerCount != 5 {
		t.Errorf("BottomLayerCount = %d, want 5", info.BottomLayerCount)
	}
}

func TestEstimatePrintSeconds(t *testing.T) {
	f, offset := buildTestFile(t)
	totalLayers, err := readTotalLayers(f)
	if err != nil {
		t.Fatal(err)
	}
	info, err := readSlicerInfo(f, offset)
	if err != nil {
		t.Fatal(err)
	}

	got := estimatePrintSeconds(totalLayers, info)

	// The real total for this exact file, computed from live GET_PRINT_STATUS
	// timestamps this session: started 5:54:58 PM, at 7:49:20 PM was 62.2%
	// with 01:03:53 remaining -> elapsed(6862s) + remaining(3833s) = 10695s
	// (~2.97h). Our estimate can't be exact (no initial Z-homing or
	// per-layer rest time in the model), but should land within ~15%.
	const realTotalSeconds = 10695
	diff := got - realTotalSeconds
	if diff < 0 {
		diff = -diff
	}
	if pct := float64(diff) / realTotalSeconds; pct > 0.15 {
		t.Errorf("estimatePrintSeconds = %d (%.1fh), want within 15%% of real total %ds (%.1fh) - off by %.1f%%",
			got, float64(got)/3600, realTotalSeconds, realTotalSeconds/3600.0, pct*100)
	}
}

func TestEstimatePrintSeconds_ZeroSpeedNoPanic(t *testing.T) {
	info := &slicerInfo{
		ExposureTime:       2.5,
		BottomExposureTime: 35,
		BottomLayerCount:   5,
		LiftSpeed:          0, // must not divide by zero
		RetractSpeed:       0,
		BottomLiftSpeed:    0,
	}
	got := estimatePrintSeconds(10, info)
	if got < 0 {
		t.Errorf("estimatePrintSeconds with zero speeds = %d, want >= 0", got)
	}
}
