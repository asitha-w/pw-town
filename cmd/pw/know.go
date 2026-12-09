package main

import (
	"github.com/spf13/cobra"
)

func newKnow() *cobra.Command {
	know := &cobra.Command{
		Use:   "know",
		Short: "Town knowledge: the town's typed memory of work, systems and people",
	}
	for _, v := range knowVerbs {
		know.AddCommand(v.command())
	}
	know.AddCommand(newKnowImport(), newKnowDump(), newKnowLoad())
	return know
}
