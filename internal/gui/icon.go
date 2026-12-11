package gui

import (
	_ "embed"
	"encoding/binary"
)

//go:embed assets/icon.ico
var appIconICO []byte

// selectICOFrame parses a standard Windows .ico container (6-byte ICONDIR +
// 16-byte ICONDIRENTRY table) and returns the image frame that best matches
// targetSize pixels (preferring the smallest frame >= targetSize, or the largest
// available frame if all are smaller, tie-breaking by highest bit depth).
func selectICOFrame(icoData []byte, targetSize int) ([]byte, bool) {
	if len(icoData) < 6 {
		return nil, false
	}
	reserved := binary.LittleEndian.Uint16(icoData[0:2])
	typ := binary.LittleEndian.Uint16(icoData[2:4])
	count := int(binary.LittleEndian.Uint16(icoData[4:6]))
	if reserved != 0 || typ != 1 || count <= 0 || len(icoData) < 6+count*16 {
		return nil, false
	}

	var (
		bestGE     []byte
		bestGESize int
		bestGEBPP  uint16
		bestLT     []byte
		bestLTSize int
		bestLTBPP  uint16
	)

	for i := 0; i < count; i++ {
		ent := icoData[6+i*16 : 6+(i+1)*16]
		w := int(ent[0])
		if w == 0 {
			w = 256
		}
		h := int(ent[1])
		if h == 0 {
			h = 256
		}
		size := w
		if h > size {
			size = h
		}
		bpp := binary.LittleEndian.Uint16(ent[6:8])
		bytesInRes := binary.LittleEndian.Uint32(ent[8:12])
		offset := binary.LittleEndian.Uint32(ent[12:16])
		if bytesInRes == 0 || uint64(offset)+uint64(bytesInRes) > uint64(len(icoData)) {
			continue
		}
		frame := icoData[offset : offset+bytesInRes]
		if size >= targetSize {
			if bestGE == nil || size < bestGESize || (size == bestGESize && bpp > bestGEBPP) {
				bestGE, bestGESize, bestGEBPP = frame, size, bpp
			}
		} else if bestLT == nil || size > bestLTSize || (size == bestLTSize && bpp > bestLTBPP) {
			bestLT, bestLTSize, bestLTBPP = frame, size, bpp
		}
	}
	if bestGE != nil {
		return bestGE, true
	}
	if bestLT != nil {
		return bestLT, true
	}
	return nil, false
}
