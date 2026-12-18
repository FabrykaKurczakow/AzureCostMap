package model

import "testing"

func TestNormalizeResources_LowercasesKeysAndKeepsRaw(t *testing.T) {
	t.Parallel()

	in := []Resource{
		{
			IDRaw:          "/subscriptions/AB-CD/resourceGroups/My-RG/providers/Microsoft.Compute/virtualMachines/MyVM",
			Name:           "MyVM",
			Type:           "Microsoft.Compute/virtualMachines",
			SubscriptionID: "AB-CD",
			ResourceGroup:  "My-RG",
			Tags:           map[string]any{"env": "prod"},
		},
	}

	rows, collisions := NormalizeResources(in)
	if len(collisions) != 0 {
		t.Fatalf("unexpected collisions: %v", collisions)
	}
	if len(rows) != 1 {
		t.Fatalf("got %d rows, want 1", len(rows))
	}
	r := rows[0]
	if r.ResourceID != "/subscriptions/ab-cd/resourcegroups/my-rg/providers/microsoft.compute/virtualmachines/myvm" {
		t.Errorf("resource_id not lowercased: %q", r.ResourceID)
	}
	if r.IDRaw != in[0].IDRaw {
		t.Errorf("id_raw not preserved: %q", r.IDRaw)
	}
	if r.SubscriptionID != "ab-cd" {
		t.Errorf("subscription_id not lowercased: %q", r.SubscriptionID)
	}
	if r.ResourceGroup != "my-rg" {
		t.Errorf("resource_group not lowercased: %q", r.ResourceGroup)
	}
	if r.Type != "microsoft.compute/virtualmachines" {
		t.Errorf("type not lowercased: %q", r.Type)
	}
	if r.TagsJSON != `{"env":"prod"}` {
		t.Errorf("tags_json = %q", r.TagsJSON)
	}
}

func TestNormalizeResources_DetectsCollisionAndKeepsFirst(t *testing.T) {
	t.Parallel()

	in := []Resource{
		{IDRaw: "/sub/RG/providers/p/r/Name", Name: "first", SubscriptionID: "s"},
		{IDRaw: "/sub/RG/providers/p/r/name", Name: "second", SubscriptionID: "s"}, // collides on lowercase
	}

	rows, collisions := NormalizeResources(in)
	if len(collisions) != 1 {
		t.Fatalf("got %d collisions, want 1", len(collisions))
	}
	if len(rows) != 1 {
		t.Fatalf("got %d rows, want 1 (collision must not produce a second node)", len(rows))
	}
	if rows[0].Name != "first" {
		t.Errorf("collision kept the wrong row: %q (want first)", rows[0].Name)
	}
	c := collisions[0]
	if c.FirstRaw != "/sub/RG/providers/p/r/Name" || c.OtherRaw != "/sub/RG/providers/p/r/name" {
		t.Errorf("collision record wrong: %+v", c)
	}
}

func TestNormalizeResources_DeduplicatesIdenticalRawIDs(t *testing.T) {
	t.Parallel()

	in := []Resource{
		{IDRaw: "/sub/rg/r/x", Name: "x", SubscriptionID: "s"},
		{IDRaw: "/sub/rg/r/x", Name: "x", SubscriptionID: "s"},
	}
	rows, collisions := NormalizeResources(in)
	if len(collisions) != 0 {
		t.Fatalf("identical raw ids must not be reported as collisions: %v", collisions)
	}
	if len(rows) != 1 {
		t.Fatalf("got %d rows, want 1 (identical ids dedup)", len(rows))
	}
}

func TestNormalizeResources_EmptyTagsSerializeToEmptyObject(t *testing.T) {
	t.Parallel()

	rows, _ := NormalizeResources([]Resource{{IDRaw: "/a", SubscriptionID: "s"}})
	if rows[0].TagsJSON != "{}" {
		t.Errorf("empty tags_json = %q, want {}", rows[0].TagsJSON)
	}
}

func TestUniqueLowerSubscriptionIDs(t *testing.T) {
	t.Parallel()

	got := UniqueLowerSubscriptionIDs(
		toResourceRows("s2", "s1", "s1"),
		toGroupRows("s3", "s1"),
	)
	want := []string{"s1", "s2", "s3"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

func toResourceRows(subscriptions ...string) []ResourceNode {
	out := make([]ResourceNode, 0, len(subscriptions))
	for _, s := range subscriptions {
		out = append(out, ResourceNode{SubscriptionID: s})
	}
	return out
}

func toGroupRows(subscriptions ...string) []ResourceGroupNode {
	out := make([]ResourceGroupNode, 0, len(subscriptions))
	for _, s := range subscriptions {
		out = append(out, ResourceGroupNode{SubscriptionID: s})
	}
	return out
}
