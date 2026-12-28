package main

import (
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/rjeczalik/notify"
)

func syncFolderPath(path string) (string, error) {
	absPath, err := filepath.Abs(path)

	if err != nil {
		return "", err
	}

	return filepath.EvalSymlinks(absPath)
}

type chunk struct {

	// as we chunk we can work on that chunk (pipelining)
	// what if the system crashes midway while chunking?
	// we need like some kind of journal	s
	// it needs to be robut but how?
	//
	//
}

// THIS IS A MINCDC chunker
type Chunker struct {
	// chunk the file
	MIN_CHUNK_SIZE     int8
	MAX_CHUNK_SIZE     int8
	AVERAGE_CHUNK_SIZE int8
	A                  uint32
	B                  uint32

	// i need to open the file?
	file *os.File
}

func main() {

	chunker := Chunker{
		MIN_CHUNK_SIZE:     8,
		MAX_CHUNK_SIZE:     64,
		AVERAGE_CHUNK_SIZE: 16,
		A:                  0x915f77f5,
		B:                  0x34636463,
	}

	events := make(chan notify.EventInfo, 1024)

	path, err := syncFolderPath("/Users/yakult/Documents/sync-folder/")
	fmt.Print(path)

	if err != nil {
		log.Fatal(err)
	}

	if err := notify.Watch(filepath.Join(path, "..."), events, notify.All); err != nil {
		log.Fatal(err)
	}

	defer notify.Stop(events)

	for e := range events {
		fmt.Print(e.Path())
	}

}
