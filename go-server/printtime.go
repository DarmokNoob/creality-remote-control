package main

import (
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"unicode/utf16"
)

// Estimates print duration straight from a .cxdlp file's own header/settings,
// so a rough time is available before a print is even started - GET_PRINT_STATUS
// only reports these fields once PrinterUI has actually begun a print.
//
// Reverse-engineered from a real file on this printer (a Halot One CL-60),
// cross-checked field-by-field against UVtools' public CXDLP format template
// (github.com/sn4k3/UVtools, Scripts/010 Editor/cxdlp.bt) and against real
// values GET_PRINT_STATUS reported for the same file while it printed.
//
// Two sections, two different byte orders (confirmed empirically, not a typo):
//   - File header (near byte 0): big-endian length-prefixed fields.
//   - Settings block (deep in the file, after 3 embedded preview thumbnails):
//     little-endian throughout.
//
// slicerInfoOffset is a fixed byte offset rather than computed from a pointer
// table, because the preview thumbnails' encoded sizes appear to be constant
// for a given printer model (same LCD, same fixed preview pixel dimensions)
// - the same assumption go-server/thumbnail.go already makes for thumbOffset.
// If estimates ever come out obviously wrong, this is the first thing to
// re-verify (e.g. after a firmware update, or on a different printer model).
const slicerInfoOffset = 363416

type slicerInfo struct {
	ExposureTime       float64 // seconds, normal layer
	WaitTimeBeforeCure float64 // seconds
	BottomExposureTime float64 // seconds, bottom layers (NOT tenths - see readSlicerInfo)
	BottomLayerCount   int
	BottomLiftHeight   float64 // mm
	BottomLiftSpeed    float64 // mm/s
	LiftHeight         float64 // mm
	LiftSpeed          float64 // mm/s
	RetractSpeed       float64 // mm/s
}

// readTotalLayers walks the file header dynamically (rather than assuming a
// fixed offset) since the header's length depends on the printer model name
// string, which this function reads and skips past rather than hardcoding.
func readTotalLayers(f *os.File) (int, error) {
	if _, err := f.Seek(0, 0); err != nil {
		return 0, err
	}

	var magicSize uint32
	if err := binary.Read(f, binary.BigEndian, &magicSize); err != nil {
		return 0, err
	}
	if _, err := f.Seek(int64(magicSize), 1); err != nil {
		return 0, err
	}
	if _, err := f.Seek(2, 1); err != nil { // Version (uint16)
		return 0, err
	}

	var modelSize uint32
	if err := binary.Read(f, binary.BigEndian, &modelSize); err != nil {
		return 0, err
	}
	if _, err := f.Seek(int64(modelSize), 1); err != nil {
		return 0, err
	}

	var totalLayers uint16
	if err := binary.Read(f, binary.BigEndian, &totalLayers); err != nil {
		return 0, err
	}
	return int(totalLayers), nil
}

// readLenString reads a uint16-length-prefixed UTF-16LE string, as used for
// the three numeric-looking text fields (plate X/Y size, layer thickness) at
// the start of the settings block. consumeNulTerminator must be false for
// the last of the three (LayerThickness) - confirmed empirically against a
// real file that only the first two are NUL-terminated; the third is
// immediately followed by fixed-width numeric fields with no padding.
func readLenString(f *os.File, consumeNulTerminator bool) (string, error) {
	var length uint16
	if err := binary.Read(f, binary.LittleEndian, &length); err != nil {
		return "", err
	}
	buf := make([]byte, length)
	if _, err := io.ReadFull(f, buf); err != nil {
		return "", err
	}
	units := make([]uint16, length/2)
	for i := range units {
		units[i] = binary.LittleEndian.Uint16(buf[i*2:])
	}
	s := string(utf16.Decode(units))
	if consumeNulTerminator {
		if _, err := f.Seek(2, 1); err != nil {
			return "", err
		}
	}
	return s, nil
}

func readSlicerInfo(f *os.File, offset int64) (*slicerInfo, error) {
	if _, err := f.Seek(offset, 0); err != nil {
		return nil, err
	}

	// Skip PlateformX, PlateformY, LayerThickness - not needed for the time
	// estimate, but must be consumed in order to reach the fields after them.
	nulTerminated := []bool{true, true, false}
	for _, hasNul := range nulTerminated {
		if _, err := readLenString(f, hasNul); err != nil {
			return nil, err
		}
	}

	readU16 := func() (uint16, error) {
		var v uint16
		err := binary.Read(f, binary.LittleEndian, &v)
		return v, err
	}

	exposureTime, err := readU16()
	if err != nil {
		return nil, err
	}
	waitTimeBeforeCure, err := readU16()
	if err != nil {
		return nil, err
	}
	bottomExposureTime, err := readU16()
	if err != nil {
		return nil, err
	}
	bottomLayerCount, err := readU16()
	if err != nil {
		return nil, err
	}
	bottomLiftHeight, err := readU16()
	if err != nil {
		return nil, err
	}
	bottomLiftSpeed, err := readU16()
	if err != nil {
		return nil, err
	}
	liftHeight, err := readU16()
	if err != nil {
		return nil, err
	}
	liftSpeed, err := readU16()
	if err != nil {
		return nil, err
	}
	retractSpeed, err := readU16()
	if err != nil {
		return nil, err
	}
	// BottomLightPWM, LightPWM follow but aren't needed here.

	return &slicerInfo{
		// Confirmed empirically against a real file + GET_PRINT_STATUS: only
		// ExposureTime is stored in tenths of a second - BottomExposureTime
		// is whole seconds, an asymmetry in the format itself, not a bug here.
		ExposureTime:       float64(exposureTime) / 10.0,
		WaitTimeBeforeCure: float64(waitTimeBeforeCure),
		BottomExposureTime: float64(bottomExposureTime),
		BottomLayerCount:   int(bottomLayerCount),
		BottomLiftHeight:   float64(bottomLiftHeight),
		BottomLiftSpeed:    float64(bottomLiftSpeed),
		LiftHeight:         float64(liftHeight),
		LiftSpeed:          float64(liftSpeed),
		RetractSpeed:       float64(retractSpeed),
	}, nil
}

// estimatePrintSeconds sums exposure time plus lift/retract travel time
// (distance / speed) per layer, split between bottom and normal layers.
// This is a rough estimate, not a replacement for the printer's own live
// printRemainTime once printing actually starts: it can't account for the
// few seconds of initial Z-homing before the first layer, or any per-layer
// rest/settle delays the format doesn't expose here.
func estimatePrintSeconds(totalLayers int, s *slicerInfo) int {
	bottomLayers := s.BottomLayerCount
	if bottomLayers > totalLayers {
		bottomLayers = totalLayers
	}
	normalLayers := totalLayers - bottomLayers

	bottomLiftSec := 0.0
	if s.BottomLiftSpeed > 0 {
		bottomLiftSec = s.BottomLiftHeight / s.BottomLiftSpeed
	}
	bottomRetractSec := 0.0
	if s.RetractSpeed > 0 {
		bottomRetractSec = s.BottomLiftHeight / s.RetractSpeed
	}
	bottomLayerSeconds := s.BottomExposureTime + s.WaitTimeBeforeCure + bottomLiftSec + bottomRetractSec

	liftSec := 0.0
	if s.LiftSpeed > 0 {
		liftSec = s.LiftHeight / s.LiftSpeed
	}
	retractSec := 0.0
	if s.RetractSpeed > 0 {
		retractSec = s.LiftHeight / s.RetractSpeed
	}
	normalLayerSeconds := s.ExposureTime + s.WaitTimeBeforeCure + liftSec + retractSec

	total := float64(bottomLayers)*bottomLayerSeconds + float64(normalLayers)*normalLayerSeconds
	return int(total)
}

// estimateLoadedFilePrintTime reads whatever's currently on internal storage
// and estimates its print time. Returns an error if nothing's loaded or the
// file can't be parsed (e.g. an unexpected format/offset) - callers should
// treat that as "no estimate available" rather than a hard failure.
func estimateLoadedFilePrintTime() (int, error) {
	files, err := listCxdlpFiles(internalPath)
	if err != nil {
		return 0, err
	}
	if len(files) == 0 {
		return 0, errors.New("no file loaded")
	}

	f, err := os.Open(filepath.Join(internalPath, files[0]))
	if err != nil {
		return 0, err
	}
	defer f.Close()

	totalLayers, err := readTotalLayers(f)
	if err != nil {
		return 0, err
	}
	info, err := readSlicerInfo(f, slicerInfoOffset)
	if err != nil {
		return 0, err
	}

	return estimatePrintSeconds(totalLayers, info), nil
}
