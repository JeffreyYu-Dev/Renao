package mincdchash4_test

import (
	"fmt"
	"io"
	"log"
	"strings"

	"daemon/internal/mincdchash4"
)

const text = "Hello, world! This is an example of MinCDC chunking."

func ExampleChunker_Chunks() {
	c, err := mincdchash4.New(8, 16)
	if err != nil {
		log.Fatal(err)
	}
	for off, chunk := range c.Chunks([]byte(text)) {
		fmt.Printf("%d %q\n", off, chunk)
	}
	// Output:
	// 0 "Hello, world"
	// 12 "! This is "
	// 22 "an example "
	// 33 "of MinCDC chu"
	// 46 "nking."
}

func ExampleReader() {
	c, err := mincdchash4.New(8, 16)
	if err != nil {
		log.Fatal(err)
	}
	r := c.NewReader(strings.NewReader(text))
	for {
		chunk, err := r.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			log.Fatal(err)
		}
		fmt.Printf("%d %q\n", chunk.Offset, chunk.Data)
	}
	// Output:
	// 0 "Hello, world"
	// 12 "! This is "
	// 22 "an example "
	// 33 "of MinCDC chu"
	// 46 "nking."
}
