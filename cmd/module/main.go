package main

import (
	"beanjamin/chorewheel"
	"beanjamin/coffee"
	"beanjamin/crm"
	"beanjamin/customerdetector"
	"beanjamin/dialcontrolmotion"
	"beanjamin/ipadcamera"
	"beanjamin/maintenancesensor"
	"beanjamin/multiposesexecutionswitch"
	"beanjamin/orderissuesensor"
	"beanjamin/ordersensor"
	"beanjamin/refilldisplay"

	"go.viam.com/rdk/components/camera"
	"go.viam.com/rdk/components/sensor"
	toggleswitch "go.viam.com/rdk/components/switch"
	"go.viam.com/rdk/module"
	"go.viam.com/rdk/resource"
	generic "go.viam.com/rdk/services/generic"
)

func main() {
	module.ModularMain(
		resource.APIModel{API: generic.API, Model: coffee.Model},
		resource.APIModel{API: toggleswitch.API, Model: multiposesexecutionswitch.Model},
		resource.APIModel{API: sensor.API, Model: maintenancesensor.Model},
		resource.APIModel{API: sensor.API, Model: ordersensor.Model},
		resource.APIModel{API: sensor.API, Model: orderissuesensor.Model},
		resource.APIModel{API: generic.API, Model: dialcontrolmotion.Model},
		resource.APIModel{API: generic.API, Model: customerdetector.Model},
		resource.APIModel{API: generic.API, Model: crm.Model},
		resource.APIModel{API: generic.API, Model: chorewheel.Model},
		resource.APIModel{API: generic.API, Model: refilldisplay.Model},
		resource.APIModel{API: camera.API, Model: ipadcamera.Model},
	)
}
