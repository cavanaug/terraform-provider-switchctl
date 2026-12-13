package main

import (
	"context"
	"log"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"

	"github.com/cavanaug/terraform-provider-switchctl/internal/switchctlprovider"
)

func main() {
	err := providerserver.Serve(context.Background(), switchctlprovider.New, providerserver.ServeOpts{
		Address: "registry.terraform.io/cavanaug/switchctl",
	})
	if err != nil {
		log.Fatal(err)
	}
}
