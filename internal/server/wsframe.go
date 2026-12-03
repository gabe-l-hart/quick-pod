package server

import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"io"
)

// computeAccept implements the WebSocket accept key derivation (RFC 6455 §4.2.2).
func computeAccept(key string) string {
	const magic = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
	h := sha1.New()
	h.Write([]byte(key + magic))
	return base64.StdEncoding.EncodeToString(h.Sum(nil))
}

func newWSConn(conn io.ReadWriteCloser, br *bufio.Reader) *wsConn {
	if br == nil {
		br = bufio.NewReader(conn)
	}
	return &wsConn{
		conn: conn,
		bufr: &wsReader{r: br},
		bufw: &wsWriter{w: conn},
	}
}

// wsReader reads RFC 6455 frames from the client (masked).
type wsReader struct {
	r *bufio.Reader
}

func (r *wsReader) ReadFrame() (opcode int, payload []byte, err error) {
	// Read header (2 bytes).
	b0, err := r.r.ReadByte()
	if err != nil {
		return 0, nil, err
	}
	b1, err := r.r.ReadByte()
	if err != nil {
		return 0, nil, err
	}
	fin := b0&0x80 != 0
	opcode = int(b0 & 0x0F)
	masked := b1&0x80 != 0
	length := int64(b1 & 0x7F)

	switch length {
	case 126:
		var ext [2]byte
		if _, err := io.ReadFull(r.r, ext[:]); err != nil {
			return 0, nil, err
		}
		length = int64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err := io.ReadFull(r.r, ext[:]); err != nil {
			return 0, nil, err
		}
		length = int64(binary.BigEndian.Uint64(ext[:]))
	}
	var maskKey [4]byte
	if masked {
		if _, err := io.ReadFull(r.r, maskKey[:]); err != nil {
			return 0, nil, err
		}
	}
	payload = make([]byte, length)
	if length > 0 {
		if _, err := io.ReadFull(r.r, payload); err != nil {
			return 0, nil, err
		}
		if masked {
			for i := range payload {
				payload[i] ^= maskKey[i%4]
			}
		}
	}
	_ = fin // we only expect single-frame messages from client for our simple protocol
	return opcode, payload, nil
}

// wsWriter writes unmasked frames to the client.
type wsWriter struct {
	w io.Writer
}

func (w *wsWriter) WriteText(data []byte) error {
	return w.writeFrame(1, data)
}

func (w *wsWriter) WriteBinary(data []byte) error {
	return w.writeFrame(2, data)
}

func (w *wsWriter) writeFrame(opcode int, payload []byte) error {
	// Server → client frames are NOT masked (RFC 6455 §5.1).
	var header []byte
	b0 := byte(0x80 | opcode) // FIN + opcode
	header = append(header, b0)

	n := len(payload)
	switch {
	case n < 126:
		header = append(header, byte(n))
	case n < 65536:
		header = append(header, 126)
		var ext [2]byte
		binary.BigEndian.PutUint16(ext[:], uint16(n))
		header = append(header, ext[:]...)
	default:
		header = append(header, 127)
		var ext [8]byte
		binary.BigEndian.PutUint64(ext[:], uint64(n))
		header = append(header, ext[:]...)
	}
	if _, err := w.w.Write(header); err != nil {
		return err
	}
	if n > 0 {
		if _, err := w.w.Write(payload); err != nil {
			return err
		}
	}
	return nil
}


