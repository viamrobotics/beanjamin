package order

// Status is this machine's menu as get_queue reports it under "menu": every
// drink prepare_order may name and whether this machine makes it, plus the
// beans, milks and spices an order may name. The schema is documented in the
// README's get_queue section. Lists are []any because structpb, which
// serializes the response, rejects typed slices.
func (m Menu) Status() map[string]any {
	drinks := make([]any, len(catalog))
	for i, d := range catalog {
		ok, reason := d.availableOn(m)
		entry := map[string]any{"id": d.id, "available": ok}
		if !ok {
			entry["reason"] = reason
		}
		drinks[i] = entry
	}
	return map[string]any{
		"drinks": drinks,
		"beans":  stringsAsAny(m.BeanOptions()),
		"milks":  stringsAsAny(m.Milks),
		"spices": stringsAsAny(m.Spices),
	}
}

func stringsAsAny(ss []string) []any {
	out := make([]any, len(ss))
	for i, s := range ss {
		out[i] = s
	}
	return out
}
