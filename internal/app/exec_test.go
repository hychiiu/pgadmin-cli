package app

import (
	"testing"
	"time"
)

func TestValidatePlan(t *testing.T) {
	now := time.Now()
	ok := Plan{CreatedAt: now, ExpiresAt: now.Add(planTTL), MaxRows: 100, PreviewRows: 20}
	if err := validatePlan(&ok); err != nil {
		t.Fatalf("valid plan rejected: %v", err)
	}
	bad := map[string]func(p *Plan){
		"long lifetime":   func(p *Plan) { p.ExpiresAt = p.CreatedAt.Add(24 * time.Hour) },
		"future creation": func(p *Plan) { p.CreatedAt, p.ExpiresAt = now.Add(time.Hour), now.Add(time.Hour+planTTL) },
		"zero creation":   func(p *Plan) { p.CreatedAt = time.Time{} },
		"max rows high":   func(p *Plan) { p.MaxRows = maxMaxRows + 1 },
		"max rows zero":   func(p *Plan) { p.MaxRows = 0 },
		"preview high":    func(p *Plan) { p.PreviewRows = 5000 },
	}
	for name, mutate := range bad {
		p := ok
		mutate(&p)
		if err := validatePlan(&p); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
