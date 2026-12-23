package chrome

const (
	fnvOffset64 = 14695981039346656037
	fnvPrime64  = 1099511628211
)

func fnvInit() uint64 {
	return fnvOffset64
}

func fnvByte(h uint64, b byte) uint64 {
	h ^= uint64(b)
	return h * fnvPrime64
}

func fnvBool(h uint64, v bool) uint64 {
	if v {
		return fnvByte(h, 1)
	}
	return fnvByte(h, 0)
}

func fnvInt(h uint64, v int) uint64 {
	return fnvUint64(h, uint64(v))
}

func fnvUint64(h uint64, v uint64) uint64 {
	for i := 0; i < 8; i++ {
		h ^= v & 0xff
		h *= fnvPrime64
		v >>= 8
	}
	return h
}

func fnvStr(h uint64, s string) uint64 {
	h = fnvUint64(h, uint64(len(s)))
	for i := 0; i < len(s); i++ {
		h ^= uint64(s[i])
		h *= fnvPrime64
	}
	return fnvByte(h, 0x1e)
}
