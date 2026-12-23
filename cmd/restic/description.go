package main

import (
	"fmt"
	"strings"

	"github.com/restic/restic/internal/errors"
	"github.com/restic/restic/internal/textfile"
	"github.com/spf13/pflag"
)

type descriptionOptions struct {
	Description     string
	DescriptionFile string

	DescriptionFlag *pflag.Flag
}

func (opts *descriptionOptions) AddFlags(f *pflag.FlagSet) {
	f.StringVar(&opts.Description, "description", "", "set the description of this snapshot")
	f.StringVar(&opts.DescriptionFile, "description-file", "", "set the description of this snapshot to the content of the file")

	opts.DescriptionFlag = f.Lookup("description")
}

func (opts *descriptionOptions) Check() error {
	if opts.Description != "" && opts.DescriptionFile != "" {
		return errors.Fatal("--description and --description-file cannot be used together")
	}

	return nil
}

func (opts *descriptionOptions) empty() bool {
	return opts.Description == "" && opts.DescriptionFile == "" && (opts.DescriptionFlag == nil || !opts.DescriptionFlag.Changed)
}

const maxDescriptionLength = 4096

var descriptionTooLargeErr = fmt.Errorf("the provided description exceeds the maximum length of %d bytes", maxDescriptionLength)

// readDescription returns the description text specified by either the
// `--description` option or the content of the `--description-file`
func (opts descriptionOptions) readDescription() (string, error) {
	description := opts.Description
	if opts.DescriptionFile != "" {
		// Read snapshot description from file
		data, err := textfile.Read(opts.DescriptionFile)
		if err != nil {
			return "", err
		}
		description, _ = strings.CutSuffix(string(data), "\n")
	}

	if len(description) > maxDescriptionLength {
		return "", descriptionTooLargeErr
	}

	return description, nil
}
