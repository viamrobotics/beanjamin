package coffee

import (
	"context"
	"fmt"

	"beanjamin/coffee/order"
)

func (s *beanjaminCoffee) readyForDelivery(ctx context.Context, o order.Order) error {
	drink := o.Label()
	text := fmt.Sprintf("%s ready for delivery!", drink)
	if name := o.DisplayName(); name != "" {
		text = fmt.Sprintf("%s for %s, ready for delivery!", drink, name)
	}
	return s.speaker.SayAlways(ctx, text)
}
