package ai

import "math"

func sma(v []float64, n int) (float64, bool) {
	if n <= 0 || len(v) < n {
		return 0, false
	}
	sum := 0.0
	for _, x := range v[len(v)-n:] {
		sum += x
	}
	return sum / float64(n), true
}

func mean(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	sum := 0.0
	for _, x := range v {
		sum += x
	}
	return sum / float64(len(v))
}

// populationStd returns the population standard deviation of v.
func populationStd(v []float64) float64 {
	if len(v) < 2 {
		return 0
	}
	m := mean(v)
	var sum float64
	for _, x := range v {
		d := x - m
		sum += d * d
	}
	return math.Sqrt(sum / float64(len(v)))
}

// rsi returns the Wilder-style RSI over the last period changes, or 50 when
// there is not enough history.
func rsi(v []float64, period int) float64 {
	if period <= 0 {
		period = 14
	}
	if len(v) <= period {
		return 50
	}
	gains, losses := 0.0, 0.0
	start := len(v) - period
	for i := start; i < len(v); i++ {
		change := v[i] - v[i-1]
		if change > 0 {
			gains += change
		} else {
			losses -= change
		}
	}
	avgGain := gains / float64(period)
	avgLoss := losses / float64(period)
	if avgLoss == 0 {
		if avgGain == 0 {
			return 50
		}
		return 100
	}
	rs := avgGain / avgLoss
	return 100 - 100/(1+rs)
}

func bollinger(v []float64, period int, k float64) (lower, mid, upper float64, ok bool) {
	if period <= 0 || len(v) < period {
		return 0, 0, 0, false
	}
	window := v[len(v)-period:]
	mid = mean(window)
	sd := populationStd(window)
	return mid - k*sd, mid, mid + k*sd, true
}

func highest(v []float64, n int) (float64, bool) {
	if n <= 0 || len(v) < n {
		return 0, false
	}
	window := v[len(v)-n:]
	h := window[0]
	for _, x := range window[1:] {
		if x > h {
			h = x
		}
	}
	return h, true
}

func lowest(v []float64, n int) (float64, bool) {
	if n <= 0 || len(v) < n {
		return 0, false
	}
	window := v[len(v)-n:]
	l := window[0]
	for _, x := range window[1:] {
		if x < l {
			l = x
		}
	}
	return l, true
}

// volatility returns populationStd(last min(n, len) simple returns).
func volatility(v []float64, n int) float64 {
	if len(v) < 3 {
		return 0
	}
	if n <= 0 || n > len(v)-1 {
		n = len(v) - 1
	}
	rets := make([]float64, 0, n)
	for i := len(v) - n; i < len(v); i++ {
		if v[i-1] > 0 {
			rets = append(rets, v[i]/v[i-1]-1)
		}
	}
	return populationStd(rets)
}
