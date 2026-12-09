// Command dalcy-ui opens a folder of media in the browser and edits it with dalcy.
package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, "usage: dalcy-ui <folder>")
	os.Exit(2)
}
