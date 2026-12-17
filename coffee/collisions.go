package coffee

var coffeeBrewingCollisions = []AllowedCollision{
	{Frame1: componentFilter, Frame2: "coffee-machine-actuation-area"},
	{Frame1: "portafilter-handle", Frame2: "coffee-machine-actuation-area"},
	{Frame1: componentClaws, Frame2: "coffee-machine-actuation-area"},
	{Frame1: "gripper:claws", Frame2: "coffee-machine-actuation-area"},
}

func grinderButtonCollisions(beans string) []AllowedCollision {
	return []AllowedCollision{{Frame1: componentFilter, Frame2: grinderShieldFrame(beans)}}
}

var filterGrabCollisions = []AllowedCollision{
	{Frame1: componentClaws, Frame2: "portafilter-handle"},
	{Frame1: "gripper:claws", Frame2: "portafilter-handle"},
	{Frame1: "gripper:case-gripper", Frame2: "portafilter-handle"},
}

var cleaningCollisions = []AllowedCollision{
	{Frame1: componentFilter, Frame2: "cleaner-top"},
	{Frame1: "portafilter-handle", Frame2: "cleaner-top"},
	{Frame1: componentClaws, Frame2: "cleaner-top"},
}

var clawCoffeeButtonCollisions = []AllowedCollision{
	{Frame1: componentClaws, Frame2: "coffee-machine-buffer-front"},
	{Frame1: "gripper:claws", Frame2: "coffee-machine-buffer-front"},
}

var filterCoffeeButtonCollisions = []AllowedCollision{
	{Frame1: componentFilter, Frame2: "coffee-machine-buffer-front"},
	{Frame1: componentFilter, Frame2: "coffee-machine-top"},
}

var heldItemMachineCollisions = []AllowedCollision{
	{Frame1: heldItemFrameName, Frame2: "coffee-machine-base"},
}

var heldItemChocolateStationCollisions = []AllowedCollision{
	{Frame1: heldItemFrameName, Frame2: frameChocolateStation},
}

var heldItemServingAreaCollisions = []AllowedCollision{
	{Frame1: heldItemFrameName, Frame2: servingAreaFrameName},
	{Frame1: heldItemFrameName, Frame2: "shelf-top"},
}

var heldItemDirtyContainerAreaCollisions = []AllowedCollision{
	{Frame1: heldItemFrameName, Frame2: dirtyContainerAreaFrameName},
}

var heldItemStagingCollisions = []AllowedCollision{
	{Frame1: heldItemFrameName, Frame2: "table"},
}

func hotWaterLeverCollisions() []AllowedCollision {
	var acs []AllowedCollision
	for _, part := range []string{frameHotWaterLever, frameHotWaterCollar} {
		acs = append(acs,
			AllowedCollision{Frame1: "gripper:claws", Frame2: part},
			AllowedCollision{Frame1: componentClaws, Frame2: part},
		)
	}
	return acs
}

var chocolateLeverCollisions = []AllowedCollision{
	{Frame1: "gripper:claws", Frame2: frameChocolateLever},
	{Frame1: componentClaws, Frame2: frameChocolateLever},
}

func doorOpenCollisions(graspFrame string) []AllowedCollision {
	return []AllowedCollision{
		{Frame1: "gripper:claws", Frame2: graspFrame},
		{Frame1: componentClaws, Frame2: graspFrame},
	}
}
