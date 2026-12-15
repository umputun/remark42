package stats

import "math"

// TTest performs a one-sample or two-sample (independent) Student's t-test.
//
// For a one-sample t-test, pass the sample data as data1, nil for data2,
// and the expected population mean as populationMean.
//
// For a two-sample independent t-test (assuming equal variance), pass both
// sample datasets. The populationMean parameter is ignored in this case.
// Either sample may have a single element as long as there are at least
// three values in total, matching scipy.stats.ttest_ind.
//
// When the data has zero variance the t statistic is undefined: if the
// means being compared are equal TTest returns a t of 0 and a p-value of 1,
// otherwise it returns ErrBounds.
//
// Returns the t statistic and the two-tailed p-value.
//
// https://en.wikipedia.org/wiki/Student%27s_t-test
func TTest(data1, data2 Float64Data, populationMean float64) (t float64, pvalue float64, err error) {

	n1 := data1.Len()
	if n1 == 0 {
		return math.NaN(), math.NaN(), ErrEmptyInput
	}

	mean1, _ := Mean(data1)

	// Two-sample independent t-test (equal variance)
	if data2 != nil && data2.Len() > 0 {
		n2 := data2.Len()

		if n1+n2 < 3 {
			return math.NaN(), math.NaN(), ErrBounds
		}

		mean2, _ := Mean(data2)

		// Pool the sums of squared deviations directly, since the sample
		// variance of a single element is undefined but contributes zero
		// to the pooled variance.
		df := float64(n1 + n2 - 2)
		pooledVar := (sumOfSquaredDeviations(data1, mean1) + sumOfSquaredDeviations(data2, mean2)) / df
		if pooledVar == 0 {
			if mean1 == mean2 {
				return 0, 1.0, nil
			}
			return math.NaN(), math.NaN(), ErrBounds
		}
		se := math.Sqrt(pooledVar * (1.0/float64(n1) + 1.0/float64(n2)))
		t = (mean1 - mean2) / se
		pvalue = 2 * tSf(math.Abs(t), df)
	} else {
		// One-sample t-test
		if n1 < 2 {
			return math.NaN(), math.NaN(), ErrBounds
		}

		sd, _ := StandardDeviationSample(data1)
		if sd == 0 {
			if mean1 == populationMean {
				return 0, 1.0, nil
			}
			return math.NaN(), math.NaN(), ErrBounds
		}
		se := sd / math.Sqrt(float64(n1))
		t = (mean1 - populationMean) / se
		df := float64(n1 - 1)
		pvalue = 2 * tSf(math.Abs(t), df)
	}

	return t, pvalue, nil
}

// sumOfSquaredDeviations returns the sum of (x - mean)^2 over the input.
func sumOfSquaredDeviations(input Float64Data, mean float64) float64 {
	var ss float64
	for _, v := range input {
		ss += (v - mean) * (v - mean)
	}
	return ss
}

// tSf is the survival function for Student's t-distribution.
// It computes 1 - CDF(t, df) using the regularized incomplete beta function.
func tSf(t float64, df float64) float64 {
	t2 := t * t
	// 1-x is computed directly: for small t, x rounds toward 1 and
	// subtracting it from 1 would lose most of the significant digits.
	return 0.5 * regIncBeta(df/2.0, 0.5, df/(df+t2), t2/(df+t2))
}

// regIncBeta computes the regularized incomplete beta function I_x(a, b).
// The continued fraction below only converges for x < (a+1)/(a+b+2); for
// larger x it is evaluated through the symmetry I_x(a, b) = 1 - I_{1-x}(b, a)
// (Numerical Recipes 3rd ed., betai). The caller passes y = 1-x so that it
// can compute it without cancellation when x is close to 1.
func regIncBeta(a, b, x, y float64) float64 {
	if x == 0 {
		return 0
	}
	if x == 1 && y == 0 {
		return 1
	}

	front := math.Exp(math.Log(x)*a + math.Log(y)*b - lgammaBeta(a, b))

	if x >= (a+1.0)/(a+b+2.0) {
		return 1.0 - front/b*regIncBetaCF(b, a, y)
	}
	return front / a * regIncBetaCF(a, b, x)
}

// regIncBetaCF evaluates Lentz's continued fraction for the regularized
// incomplete beta function. It converges only for x < (a+1)/(a+b+2), which
// regIncBeta guarantees.
func regIncBetaCF(a, b, x float64) float64 {
	// Use Lentz's continued fraction algorithm
	f := 1.0
	c := 1.0
	d := clampTiny(1.0 - (a+b)*x/(a+1))
	d = 1.0 / d
	f = d

	for i := 1; i <= 200; i++ {
		m := float64(i)
		// Numerator for even step
		num := m * (b - m) * x / ((a + 2*m - 1) * (a + 2*m))
		d = clampTiny(1.0 + num*d)
		c = clampTiny(1.0 + num/c)
		d = 1.0 / d
		f *= c * d

		// Numerator for odd step
		num = -(a + m) * (a + b + m) * x / ((a + 2*m) * (a + 2*m + 1))
		d = clampTiny(1.0 + num*d)
		c = clampTiny(1.0 + num/c)
		d = 1.0 / d
		delta := c * d
		f *= delta

		if math.Abs(delta-1.0) < 1e-10 {
			break
		}
	}

	return f
}

// clampTiny prevents division by zero in Lentz's continued fraction
// algorithm by replacing near-zero values with a small constant.
func clampTiny(v float64) float64 {
	if math.Abs(v) < 1e-30 {
		return 1e-30
	}
	return v
}

// lgammaBeta computes log(Beta(a, b)) = log(Gamma(a)) + log(Gamma(b)) - log(Gamma(a+b))
func lgammaBeta(a, b float64) float64 {
	la, _ := math.Lgamma(a)
	lb, _ := math.Lgamma(b)
	lab, _ := math.Lgamma(a + b)
	return la + lb - lab
}
