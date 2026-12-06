package mlow

import "math"

func fmaxf(a, b float32) float32 {
	if a != a {
		return b
	}
	if b != b {
		return a
	}
	if a < b {
		return b
	}
	return a
}

func fminf(a, b float32) float32 {
	if a != a {
		return b
	}
	if b != b {
		return a
	}
	if b < a {
		return b
	}
	return a
}

func sqrtf(x float32) float32 {
	return float32(math.Sqrt(float64(x)))
}

func roundF32ToI32(x float32) int32 {
	return f64ToI32Sat(math.Round(float64(x)))
}

func f64ToI32Sat(v float64) int32 {
	switch {
	case v != v:
		return 0
	case v >= math.MaxInt32:
		return math.MaxInt32
	case v <= math.MinInt32:
		return math.MinInt32
	default:
		return int32(v)
	}
}
