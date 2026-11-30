package budget

import (
	"math"
	"reflect"
	"testing"
)

func TestAllocate(t *testing.T) {
	tests := []struct {
		name        string
		demands     []int
		totalBudget int
		minFloor    int
		want        []int
	}{
		{
			name:        "总需求未超预算全部拿满",
			demands:     []int{100, 0, -5, 250},
			totalBudget: 500,
			minFloor:    50,
			want:        []int{100, 0, 0, 250},
		},
		{
			name:        "短任务先满足余量在长任务间均分",
			demands:     []int{100, 1000, 1000},
			totalBudget: 900,
			minFloor:    150,
			want:        []int{100, 400, 400},
		},
		{
			name:        "保底大于均值时自动退化为均分且分摊余数",
			demands:     []int{500, 500, 500},
			totalBudget: 100,
			minFloor:    80,
			want:        []int{34, 33, 33},
		},
		{
			name:        "超大需求求和不溢出仍严守总预算",
			demands:     []int{math.MaxInt, math.MaxInt},
			totalBudget: 10,
			minFloor:    2,
			want:        []int{5, 5},
		},
		{
			name:        "零预算返回全零",
			demands:     []int{100, 200},
			totalBudget: 0,
			minFloor:    50,
			want:        []int{0, 0},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Allocate(tc.demands, tc.totalBudget, tc.minFloor)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("期望 %v，实际 %v", tc.want, got)
			}
			sum := 0
			for i, v := range got {
				if v < 0 || (tc.demands[i] > 0 && v > tc.demands[i]) || (tc.demands[i] <= 0 && v != 0) {
					t.Fatalf("第 %d 项越界: got=%d demand=%d", i, v, tc.demands[i])
				}
				sum += v
			}
			if tc.totalBudget > 0 && sum > tc.totalBudget {
				t.Fatalf("总分配 %d 超过预算 %d", sum, tc.totalBudget)
			}
		})
	}
}
