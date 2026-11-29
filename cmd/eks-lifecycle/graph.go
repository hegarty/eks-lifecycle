package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"github.com/hegarty/eks-lifecycle/internal/runx"
)

func cmdGraph(ctx context.Context, args []string) (int, error) {
	var c common
	fs := flag.NewFlagSet("graph", flag.ContinueOnError)
	addCommonFlags(fs, &c)
	format := fs.String("format", "text", "output format: text|dot|json")
	down := fs.Bool("down", false, "print the reverse (teardown) order instead of the up order")
	includeRetained := fs.Bool("include-retained", false, "with --down, include retained/foundation nodes")
	if err := fs.Parse(args); err != nil {
		return exitUsage, err
	}

	cfg, err := c.loadConfig()
	if err != nil {
		return exitGenericFailure, err
	}

	g, _, err := buildGraph(ctx, runx.ExecRunner{}, cfg)
	if err != nil {
		return exitGenericFailure, err
	}

	var order []string
	if *down {
		order = g.DownOrder(*includeRetained)
	} else {
		order = g.UpOrder()
	}

	switch *format {
	case "text":
		for i, id := range order {
			n := g.Node(id)
			fmt.Printf("%3d. %-55s %-12s tier=%-10s retain=%v\n", i+1, id, n.Kind, n.Tier, n.Retain)
		}
	case "json":
		type jsonNode struct {
			ID        string   `json:"id"`
			Kind      string   `json:"kind"`
			Tier      string   `json:"tier"`
			Retain    bool     `json:"retain"`
			DependsOn []string `json:"depends_on"`
		}
		out := make([]jsonNode, 0, len(order))
		for _, id := range order {
			n := g.Node(id)
			out = append(out, jsonNode{ID: n.ID, Kind: string(n.Kind), Tier: string(n.Tier), Retain: n.Retain, DependsOn: n.DependsOn})
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(out); err != nil {
			return exitGenericFailure, err
		}
	case "dot":
		fmt.Println("digraph eks_lifecycle {")
		for _, id := range order {
			n := g.Node(id)
			for _, dep := range n.DependsOn {
				fmt.Printf("  %q -> %q;\n", dep, id)
			}
			if len(n.DependsOn) == 0 {
				fmt.Printf("  %q;\n", id)
			}
		}
		fmt.Println("}")
	default:
		return exitUsage, fmt.Errorf("unknown --format %q (want text|dot|json)", *format)
	}

	return exitOK, nil
}
