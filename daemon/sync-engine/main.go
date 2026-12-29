package main

import (
	"database/sql"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sync-engine/mincdchash4"

	"github.com/rjeczalik/notify"
)

func syncFolderPath(path string) (string, error) {
	absPath, err := filepath.Abs(path)

	if err != nil {
		return "", err
	}

	return filepath.EvalSymlinks(absPath)
}

func chunkFile() {

}

func hashChunk() {

}

func encyptChunk() {

}

func manifest() {}

type daemon struct {
	db         *sql.DB
	syncFolder string
}

func (d *daemon) syncFolderPath() {

}

func main() {

	chunker, err := mincdchash4.New(16*1024, 64*1024)
	// hash each chunk, batch, compress,encrypt
	// create the manifest locally and on the server

	if err != nil {
		log.Fatal(err)
	}

	events := make(chan notify.EventInfo, 1024)

	path, err := syncFolderPath("/Users/yakult/Documents/sync-folder/")
	fmt.Println(path)

	if err != nil {
		log.Fatal(err)
	}

	if err := notify.Watch(filepath.Join(path, "..."), events, notify.All); err != nil {
		log.Fatal(err)
	}

	defer notify.Stop(events)

	// all the files that get touched go through the chunker
	// but before it goes we should check if it was actually modified, like same file size and check the last modified date too
	for e := range events {
		info, err := os.Stat(e.Path())

		if err != nil {
			// deletes and renames also send events, so the file may already be gone
			if !os.IsNotExist(err) {
				log.Println(err)
			}
			continue
		}

		// skip directories, there's nothing to chunk
		if !info.Mode().IsRegular() {
			continue
		}

		// print this before chunking, because an empty file has no chunks
		fmt.Println(e.Event(), e.Path(), info.Size(), "bytes")

		file, err := os.Open(e.Path())

		if err != nil {
			log.Println(err)
			continue
		}

		r := chunker.NewReader(file)

		for {
			chunk, err := r.Next()
			if err == io.EOF {
				break
			}

			if err != nil {
				log.Println(err)
				break
			}

			fmt.Println(e.Path(), len(chunk.Data), chunk.Offset)
		}

		file.Close()
	}

}
