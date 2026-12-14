package stats

import "sort"

// Sample returns sample from input with replacement or without
func Sample(input Float64Data, takenum int, replacement bool) ([]float64, error) {

	if input.Len() == 0 {
		return nil, EmptyInputErr
	}

	if takenum < 0 {
		return nil, BoundsErr
	}

	length := input.Len()
	if replacement {

		result := Float64Data{}

		// In every step, randomly take the num for
		rngMu.Lock()
		for i := 0; i < takenum; i++ {
			idx := rng.Intn(length)
			result = append(result, input[idx])
		}
		rngMu.Unlock()

		return result, nil

	} else if !replacement && takenum <= length {

		// Get permutation of number of indexies
		rngMu.Lock()
		perm := rng.Perm(length)
		rngMu.Unlock()
		result := Float64Data{}

		// Get element of input by permutated index
		for _, idx := range perm[0:takenum] {
			result = append(result, input[idx])
		}

		return result, nil

	}

	return nil, BoundsErr
}

// StableSample like stable sort, it returns samples from input while keeps the order of original data.
func StableSample(input Float64Data, takenum int) ([]float64, error) {
	if input.Len() == 0 {
		return nil, EmptyInputErr
	}

	if takenum < 0 {
		return nil, BoundsErr
	}

	length := input.Len()

	if takenum <= length {

		rngMu.Lock()
		perm := rng.Perm(length)
		rngMu.Unlock()
		perm = perm[0:takenum]
		// Sort perm before applying
		sort.Ints(perm)
		result := Float64Data{}

		for _, idx := range perm {
			result = append(result, input[idx])
		}

		return result, nil

	}

	return nil, BoundsErr
}
