package cli

import (
	"fmt"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/kshitijskumar/dom/internal/provider"
)

func runModels(args []string, reg provider.Registry) int {
	fs := newFlagSet("models")
	refresh := fs.Bool("refresh", false, "bypass the cache and re-probe local provider CLIs")
	asJSON := fs.Bool("json", false, "print JSON")
	if _, err := parseArgs(fs, args, 0); err != nil {
		return parseExit(err)
	}
	eng, err := openEngine(reg)
	if err != nil {
		return failure("%v", err)
	}
	ctx, stop := signalContext()
	defer stop()
	snap := eng.ListModels(ctx, *refresh)
	if *asJSON {
		return printJSON(snap)
	}
	printCatalogSnapshot(snap)
	return exitOK
}

func printCatalogSnapshot(snap provider.CatalogSnapshot) {
	if len(snap.UserAliases) > 0 {
		fmt.Println("User Aliases:")
		tw := tabwriter.NewWriter(os.Stdout, 2, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "  ALIAS\tPROVIDER\tMODEL\tEFFORT")
		for _, a := range snap.UserAliases {
			eff := string(a.Effort)
			if eff == "" {
				eff = "-"
			}
			fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\n", a.Alias, a.Provider, a.Model, eff)
		}
		tw.Flush()
		fmt.Println()
	}

	if len(snap.EvergreenAliases) > 0 {
		fmt.Println("Evergreen Aliases:")
		tw := tabwriter.NewWriter(os.Stdout, 2, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "  ALIAS\tPROVIDER\tTARGET")
		for _, a := range snap.EvergreenAliases {
			target := a.Model
			if target == "" {
				if a.ResolvedModel != "" {
					target = a.ResolvedModel + " (default)"
				} else {
					target = "(CLI default)"
				}
			}
			fmt.Fprintf(tw, "  %s\t%s\t%s\n", a.Alias, a.Provider, target)
		}
		tw.Flush()
		fmt.Println()
	}

	for _, p := range snap.Providers {
		header := fmt.Sprintf("Discovered Models (%s) [%s", p.Provider, p.Status)
		if p.FetchedAt != nil {
			header += ", fetched " + p.FetchedAt.Local().Format(timeFormat)
		}
		header += "]:"
		fmt.Println(header)
		if p.Error != "" {
			fmt.Printf("  error: %s\n", p.Error)
		}
		if len(p.Models) == 0 {
			fmt.Println("  (none)")
			fmt.Println()
			continue
		}
		tw := tabwriter.NewWriter(os.Stdout, 2, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "  MODEL\tALIASES\tEFFORTS\tNOTES")
		for _, m := range p.Models {
			aliases := "-"
			if len(m.ShortAliases) > 0 {
				aliases = strings.Join(m.ShortAliases, ", ")
			}
			efforts := "none"
			if len(m.SupportedEfforts) > 0 {
				parts := make([]string, len(m.SupportedEfforts))
				for i, e := range m.SupportedEfforts {
					parts[i] = string(e)
				}
				efforts = strings.Join(parts, ",")
			}
			var notes []string
			if m.CrossProvider {
				notes = append(notes, "explicit provider required")
			}
			fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\n", m.ID, aliases, efforts, strings.Join(notes, ", "))
		}
		tw.Flush()
		fmt.Println()
	}

	if len(snap.PrefixConventions) > 0 {
		fmt.Println("Prefix Conventions:")
		tw := tabwriter.NewWriter(os.Stdout, 2, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "  PREFIX\tPROVIDER")
		for _, pc := range snap.PrefixConventions {
			fmt.Fprintf(tw, "  %s*\t%s\n", pc.Prefix, pc.Provider)
		}
		tw.Flush()
	}
}
