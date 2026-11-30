package attachment

import "testing"

func TestRemainingImageBudgetSharesUserImages(t *testing.T) {
	budget := RemainingImageBudget([]int{1024}, 4, 8<<20)
	if budget.Images != 3 {
		t.Fatalf("images = %d", budget.Images)
	}
	if budget.Bytes != 8<<20-1024 {
		t.Fatalf("bytes = %d", budget.Bytes)
	}
}

func TestRemainingImageBudgetClamps(t *testing.T) {
	budget := RemainingImageBudget([]int{1, 1, 1, 1, 1}, 2, 8<<20)
	if budget.Images != 0 || budget.Bytes <= 0 {
		t.Fatalf("budget = %+v, want zero images", budget)
	}
	if !budget.Empty() {
		t.Fatal("budget with zero images should be empty")
	}

	negative := NewImageBudget(-1, -5)
	if negative.Images != 0 || negative.Bytes != 0 {
		t.Fatalf("negative budget = %+v", negative)
	}
}

func TestImageBudgetTake(t *testing.T) {
	budget := NewImageBudget(2, 100)
	next, ok := budget.Take(40)
	if !ok || next.Images != 1 || next.Bytes != 60 {
		t.Fatalf("take = %+v, %v", next, ok)
	}
	if budget.Images != 2 || budget.Bytes != 100 {
		t.Fatalf("Take mutated the receiver: %+v", budget)
	}
	if _, ok := next.Take(61); ok {
		t.Fatal("oversized image should not fit")
	}
	empty, ok := next.Take(60)
	if !ok || !empty.Empty() {
		t.Fatalf("exhausted budget = %+v, %v", empty, ok)
	}
	if _, ok := NewImageBudget(0, 100).Take(1); ok {
		t.Fatal("zero-image budget should reject")
	}
}
