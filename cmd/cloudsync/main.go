package main

import (
	"os"

	"github.com/sebday/cloudsync/internal/cloudsync"
)

func main() {
	os.Exit(cloudsync.Main(os.Args[1:]))
}
