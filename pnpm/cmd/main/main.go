package main

import (
	"github.com/buildpacks/libcnb/v2"
	"github.com/jlzhjp/buildpacks/pnpm/internal"
)

func main() {
	libcnb.BuildpackMain(internal.Detect, internal.Build)
}
