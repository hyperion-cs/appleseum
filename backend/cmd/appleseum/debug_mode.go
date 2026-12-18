package main

import "fmt"

const (
	debugWeb debugMode = "web"
	debugRaw debugMode = "raw"
)

type debugMode string

func (d *debugMode) String() string { return string(*d) }

func (d *debugMode) Set(value string) error {
	switch value {
	case "web":
		*d = debugWeb
	case "raw":
		*d = debugRaw
	default:
		return fmt.Errorf("debug mode must be web or raw")
	}
	return nil
}
