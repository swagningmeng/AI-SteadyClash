// Command icon exports the native tray artwork for the Windows resource
// compiler. Run from the module root before generating the .syso file.
package main

import (
	"log"
	"os"

	"aisteadyclash/internal/tray"
)

func main() {
	if err := os.MkdirAll("dist", 0755); err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile("dist/AI-SteadyClash.ico", tray.IconICO(), 0644); err != nil {
		log.Fatal(err)
	}
}
