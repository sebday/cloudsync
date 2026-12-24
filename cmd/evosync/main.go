package main

import (
	"os"

	"github.com/sebday/evosync/internal/evosync"
)

func main() {
	os.Exit(evosync.Main(os.Args[1:]))
}
