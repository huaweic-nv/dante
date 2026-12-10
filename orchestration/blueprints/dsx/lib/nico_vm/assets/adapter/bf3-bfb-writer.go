// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"io"
	"os"
	"strings"
)

func writeBFB(destination, curlStatus string) (err error) {
	var output *os.File
	// A failed close of the boot device is a failed transfer, also when an earlier error ends it.
	defer func() {
		if output != nil {
			if closeErr := output.Close(); err == nil {
				err = closeErr
			}
		}
	}()
	block := make([]byte, 128*1024)
	for {
		size, readErr := io.ReadFull(os.Stdin, block)
		switch readErr {
		case nil:
		case io.EOF, io.ErrUnexpectedEOF:
			// The curl process records its status before closing the pipe.
			status, err := os.ReadFile(curlStatus)
			if err != nil || strings.TrimSpace(string(status)) != "0" {
				return fmt.Errorf("curl did not complete the BFB transfer")
			}
		default:
			return readErr
		}
		if size > 0 {
			if output == nil {
				// Opening the RShim boot device starts a new boot stream.
				file, err := os.OpenFile(destination, os.O_WRONLY, 0)
				if err != nil {
					return err
				}
				output = file
			}
			if _, err := output.Write(block[:size]); err != nil {
				return err
			}
		}
		if readErr != nil {
			break
		}
	}
	if output == nil {
		return fmt.Errorf("empty BFB transfer")
	}
	return nil
}

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: bf3-bfb-writer DESTINATION CURL_STATUS")
		os.Exit(2)
	}
	if err := writeBFB(os.Args[1], os.Args[2]); err != nil {
		fmt.Fprintln(os.Stderr, "BFB writer:", err)
		os.Exit(1)
	}
}
