package main

import (
	"embed"
	"log"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/linux"
)

//go:embed all:frontend/dist
var assets embed.FS

func main() {
	app := NewApp()

	err := wails.Run(&options.App{
		Title: "Ranger Radio",
		// Same footprint as Glow Panel, so the two sit side by side on a
		// 1280x720 Pi display.
		Width:     900,
		Height:    660,
		MinWidth:  640,
		MinHeight: 420,
		AssetServer: &assetserver.Options{
			Assets: assets,
			// Pictures from the providers; see images.go.
			Handler: app,
		},
		BackgroundColour: &options.RGBA{R: 14, G: 20, B: 17, A: 1},
		OnStartup:        app.startup,
		OnShutdown:       app.shutdown,
		Bind:             []interface{}{app},
		Linux: &linux.Options{
			// As in Glow Panel: the Pi 3B's GPU gives WebKitGTK nothing but
			// flicker under labwc, so render in software.
			WebviewGpuPolicy: linux.WebviewGpuPolicyNever,
			ProgramName:      "RangerRadio",
		},
	})
	if err != nil {
		log.Fatal(err)
	}
}
