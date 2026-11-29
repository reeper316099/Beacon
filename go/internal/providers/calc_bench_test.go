package providers

import (
	"testing"
	"time"
)

func BenchmarkCalculate(b *testing.B) {
	exprs := []string{"23*1.08", "sqrt(144)+2^10", "15% of 80", "5 km to mile", "100 fahrenheit to celsius", "(1+2)*3/7", "255 to hex", "chrome"}
	now := time.Now()
	for i := 0; i < b.N; i++ {
		for _, e := range exprs {
			Calculate(e, now)
		}
	}
}
