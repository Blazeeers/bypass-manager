package flowproxy

// Limit retained receive storage to 1 MiB even after a burst. Each reader
// owns its buffer until all consumers have copied or written the payload.
var idleDatagrams = make(chan *[udpMaxDatagram]byte, 16)

func acquireDatagram() *[udpMaxDatagram]byte {
	select {
	case b := <-idleDatagrams:
		return b
	default:
		return new([udpMaxDatagram]byte)
	}
}
func releaseDatagram(b *[udpMaxDatagram]byte) {
	clear(b[:])
	select {
	case idleDatagrams <- b:
	default:
	}
}
