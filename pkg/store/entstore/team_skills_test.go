package entstore

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/SAP/astonish/pkg/store"
)

// TestTeamSkillStoreCreateAndNotFound covers the contract save_tutorial_script
// relies on: Get reports a missing skill with store.ErrSkillNotFound, and
// CreateSkill never overwrites an existing skill.
func TestTeamSkillStoreCreateAndNotFound(t *testing.T) {
	ctx := context.Background()
	st := &teamSkillStore{client: newTeamClient(t)}

	if _, err := st.Get(ctx, "missing"); !errors.Is(err, store.ErrSkillNotFound) {
		t.Fatalf("Get(missing) error = %v, want ErrSkillNotFound", err)
	}

	bob := uuid.New().String()
	if err := st.CreateSkill(ctx, &store.Skill{Name: "tutorial-x", Description: "bob's", Content: "bob's body", CreatedBy: bob}); err != nil {
		t.Fatal(err)
	}
	err := st.CreateSkill(ctx, &store.Skill{Name: "tutorial-x", Description: "alice's", Content: "alice's body", CreatedBy: uuid.New().String()})
	if !errors.Is(err, store.ErrSkillExists) {
		t.Fatalf("second CreateSkill error = %v, want ErrSkillExists", err)
	}
	got, err := st.Get(ctx, "tutorial-x")
	if err != nil {
		t.Fatal(err)
	}
	if got.Content != "bob's body" || got.Description != "bob's" || got.CreatedBy != bob {
		t.Fatalf("existing skill was changed: %+v", got)
	}
}
