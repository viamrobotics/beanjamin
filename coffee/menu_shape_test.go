package coffee

import (
	"context"
	"testing"

	"google.golang.org/protobuf/types/known/structpb"
)

// TestStatusMenuShape checks that get_queue's "menu" has the shape clients
// rely on (README, get_queue), on a machine with every drink and option on and
// on one with all of them off, and that the response still serializes through
// structpb, as RDK sends it.
func TestStatusMenuShape(t *testing.T) {
	for name, cfg := range map[string]*Config{
		"everything on": {
			BeanOptions:  []BeanOption{{Name: "decaf"}},
			CanServeIced: true, CanServeIcedLatte: true, MilkOptions: testMilks,
			CanServeMugDrinks: true, CanServeHotChocolate: true, SpiceOptions: testSpices,
		},
		"everything off": {},
	} {
		t.Run(name, func(t *testing.T) {
			st, err := newStatusService(t, cfg).Status(context.Background())
			if err != nil {
				t.Fatalf("Status error: %v", err)
			}
			// The response serializes the way RDK sends it: no typed slices.
			if _, err := structpb.NewStruct(st); err != nil {
				t.Fatalf("Status does not serialize: %v", err)
			}
			// The menu is an object in the response.
			menu, ok := st["menu"].(map[string]any)
			if !ok {
				t.Fatalf("menu = %#v, want an object", st["menu"])
			}

			// Every drink has an id, an available flag, and a reason exactly
			// when it is unavailable.
			drinks, ok := menu["drinks"].([]any)
			if !ok || len(drinks) == 0 {
				t.Fatalf("menu.drinks = %#v, want a non-empty list", menu["drinks"])
			}
			for _, raw := range drinks {
				d, ok := raw.(map[string]any)
				if !ok {
					t.Fatalf("drink %#v is not an object", raw)
				}
				if id, ok := d["id"].(string); !ok || id == "" {
					t.Errorf("drink %#v: id must be a non-empty string", d)
				}
				available, ok := d["available"].(bool)
				if !ok {
					t.Errorf("drink %#v: available must be a bool", d)
				}
				reason, hasReason := d["reason"]
				if available && hasReason {
					t.Errorf("drink %#v: an available drink has no reason", d)
				}
				if s, ok := reason.(string); !available && (!ok || s == "") {
					t.Errorf("drink %#v: an unavailable drink needs a reason", d)
				}
			}

			// The option lists are always present and hold names.
			for _, key := range []string{"beans", "milks", "spices"} {
				list, ok := menu[key].([]any)
				if !ok {
					t.Errorf("menu.%s = %#v, want a list, present even when empty", key, menu[key])
					continue
				}
				for _, v := range list {
					if s, ok := v.(string); !ok || s == "" {
						t.Errorf("menu.%s has %#v, want non-empty strings", key, v)
					}
				}
			}
			// The regular beans come first.
			if beans, _ := menu["beans"].([]any); len(beans) == 0 || beans[0] != "regular" {
				t.Errorf("menu.beans = %#v, want regular first", menu["beans"])
			}
		})
	}
}
