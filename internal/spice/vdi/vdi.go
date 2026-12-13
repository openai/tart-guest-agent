package vdi

import (
	"bytes"
	"encoding/binary"
	"io"

	"github.com/cirruslabs/tart-guest-agent/internal/spice/vd"
)

type VDI struct {
	inner      io.ReadWriter
	remaining  uint64
	header     [8]byte // Port and Size, both little-endian uint32.
	headerRead int
}

type chunkHeader struct {
	Port uint32
	Size uint32
}

func New(inner io.ReadWriter) *VDI {
	return &VDI{
		inner: inner,
	}
}

func (vdi *VDI) Read(buf []byte) (int, error) {
	// Read payload
readPayload:
	if vdi.remaining > 0 {
		toRead := min(len(buf), int(vdi.remaining))

		n, err := vdi.inner.Read(buf[:toRead])
		// Readers may return valid bytes together with EOF or another error.
		vdi.remaining -= uint64(n)

		return n, err
	}

	// A read deadline can expire partway through a header. Resume it on retry.
	n, err := io.ReadFull(vdi.inner, vdi.header[vdi.headerRead:])
	vdi.headerRead += n
	if err != nil {
		if err == io.EOF && vdi.headerRead > 0 {
			return 0, io.ErrUnexpectedEOF
		}
		return 0, err
	}

	vdi.headerRead = 0
	vdi.remaining = uint64(binary.LittleEndian.Uint32(vdi.header[4:]))

	goto readPayload
}

func (vdi *VDI) Write(buf []byte) (int, error) {
	// Write header
	buffer := &bytes.Buffer{}

	vdiChunkHeader := chunkHeader{
		Port: vd.VDP_CLIENT_PORT,
		Size: uint32(len(buf)),
	}
	if err := binary.Write(buffer, binary.LittleEndian, &vdiChunkHeader); err != nil {
		return 0, err
	}

	// Write payload
	return vdi.inner.Write(append(buffer.Bytes(), buf...))
}
