package budget

// Allocate 基于水位注水（water-filling）把 totalBudget 分配给各子任务：
//  1. 总需求 <= totalBudget 时全部按需满足；
//  2. 超出预算时先为非零需求预留有效保底 min(demands[i], min(minFloor, totalBudget/active))，
//     再让短任务先拿满、余量均分给更大任务，保证 sum(alloc) <= totalBudget 且 0 <= alloc[i] <= demands[i]。
func Allocate(demands []int, totalBudget, minFloor int) []int {
	n := len(demands)
	alloc := make([]int, n)
	if n == 0 || totalBudget <= 0 {
		return alloc
	}
	if minFloor < 0 {
		minFloor = 0
	}

	eff := make([]int, n)
	exceedsBudget := false
	slack := totalBudget
	activeCount := 0
	for i, d := range demands {
		if d > 0 {
			eff[i] = d
			activeCount++
			// 与剩余预算逐项比较而非求和，避免大需求切片（如多个 math.MaxInt）累加溢出。
			if !exceedsBudget {
				if d > slack {
					exceedsBudget = true
				} else {
					slack -= d
				}
			}
		}
	}
	if activeCount == 0 {
		return alloc
	}
	if !exceedsBudget {
		copy(alloc, eff)
		return alloc
	}

	effectiveFloor := min(minFloor, totalBudget/activeCount)
	active := make([]bool, n)
	remaining := totalBudget

	for i, d := range eff {
		if d == 0 {
			continue
		}
		active[i] = true
		if effectiveFloor > 0 {
			grant := min(d, effectiveFloor)
			alloc[i] = grant
			remaining -= grant
			if alloc[i] >= d {
				active[i] = false
				activeCount--
			}
		}
	}

	for activeCount > 0 && remaining > 0 {
		waterAdd := remaining / activeCount
		if waterAdd == 0 {
			break
		}
		settled := false
		for i := 0; i < n; i++ {
			if !active[i] {
				continue
			}
			need := eff[i] - alloc[i]
			if need <= waterAdd {
				alloc[i] = eff[i]
				remaining -= need
				active[i] = false
				activeCount--
				settled = true
			}
		}
		if !settled {
			for i := 0; i < n; i++ {
				if active[i] {
					alloc[i] += waterAdd
					remaining -= waterAdd
				}
			}
			break
		}
	}

	// 整除余数按序分摊给未满足任务，避免浪费可用预算。
	for i := 0; i < n && remaining > 0; i++ {
		if active[i] && alloc[i] < eff[i] {
			alloc[i]++
			remaining--
		}
	}
	return alloc
}
