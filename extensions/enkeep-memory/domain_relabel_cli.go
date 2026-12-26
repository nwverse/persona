package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func domainRelabelCmd(args []string) error { return runDomainRelabelCommand(args, os.Stdout, nil) }

func runDomainRelabelCommand(args []string, out io.Writer, injectedModel model.Model) error {
	if out == nil {
		out = io.Discard
	}
	fs := flag.NewFlagSet("relabel-domain", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	stateDir := fs.String("state", "", "state directory holding state.json")
	dryRun := fs.Bool("dry-run", false, "preview without modifying state.json")
	apply := fs.Bool("apply", false, "apply domain relabeling after saving mapping file")
	rollback := fs.String("rollback", "", "restore domains/categories/version from a mapping file")
	mapOut := fs.String("map-out", "", "path to write reversible mapping file")
	cachePath := fs.String("cache", "", "content-hash model review cache file")
	batchSize := fs.Int("batch-size", 20, "items per lightweight model review batch")
	limit := fs.Int("limit", 0, "max model review candidates (0: all)")
	effort := fs.String("effort", "minimal", "reasoning effort for lightweight model review")
	markComplete := fs.Bool("mark-complete", false, "stamp state.domain_relabel_version=1 on apply")
	modelDir := fs.String("model-dir", "", "file-answer model directory for offline model review")
	asJSON := fs.Bool("json", false, "emit content-free JSON summary")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *stateDir == "" {
		return errors.New("-state is required")
	}

	if strings.TrimSpace(*rollback) != "" {
		lock, err := acquireServeExclusiveLock(*stateDir)
		if err != nil {
			return fmt.Errorf("relabel-domain rollback lock: %w", err)
		}
		defer releaseServeLock(lock)
		mapping, err := curate.ReadDomainRelabelMapping(*rollback)
		if err != nil {
			return err
		}
		st, err := store.Open(*stateDir)
		if err != nil {
			return err
		}
		restored, changed, err := curate.RollbackDomainRelabel(st.S, mapping)
		if err != nil {
			return err
		}
		if changed {
			if _, err := st.SaveHotStateOnly(); err != nil {
				return err
			}
		}
		if *asJSON {
			b, _ := json.Marshal(map[string]any{"rollback": true, "restored": restored, "changed": changed, "relabel_version": st.S.DomainRelabelVersion})
			_, err = fmt.Fprintln(out, string(b))
			return err
		}
		_, err = fmt.Fprintf(out, "relabel-domain rollback: restored=%d changed=%t relabel_version=%d\n", restored, changed, st.S.DomainRelabelVersion)
		return err
	}

	willWrite := *apply && !*dryRun
	caller := injectedModel
	if caller == nil && *modelDir != "" {
		if willWrite {
			caller = model.File{Dir: *modelDir}
		} else {
			caller = ruleBackfillReadOnlyFileModel{dir: *modelDir}
		}
	}
	opts := curate.DomainRelabelOptions{
		DryRun: !willWrite, BatchSize: *batchSize, Limit: *limit, Effort: *effort,
		MarkComplete: *markComplete || (willWrite && caller != nil && *limit == 0),
		MappingPath:  *mapOut, CachePath: *cachePath, Model: caller,
	}

	if !willWrite {
		st, err := store.LoadHotReadOnly(filepath.Join(*stateDir, "state.json"))
		if err != nil {
			return err
		}
		rep, _, err := curate.RelabelDomains(context.Background(), st, opts)
		if err != nil {
			return err
		}
		return emitDomainRelabelReport(out, rep, *asJSON)
	}

	lock, err := acquireServeExclusiveLock(*stateDir)
	if err != nil {
		return fmt.Errorf("relabel-domain apply lock: %w", err)
	}
	defer releaseServeLock(lock)
	if opts.MappingPath == "" {
		opts.MappingPath = filepath.Join(*stateDir, "backups", "domain-relabel-"+time.Now().UTC().Format("20060102T150405Z")+".json")
	}
	if opts.CachePath == "" && caller != nil {
		opts.CachePath = filepath.Join(*stateDir, "domain-relabel-cache.json")
	}
	st, err := store.Open(*stateDir)
	if err != nil {
		return err
	}
	rep, _, err := curate.RelabelDomains(context.Background(), st.S, opts)
	if err != nil {
		return err
	}
	if rep.Applied {
		if _, err := st.SaveHotStateOnly(); err != nil {
			return err
		}
	}
	return emitDomainRelabelReport(out, rep, *asJSON)
}

func emitDomainRelabelReport(out io.Writer, rep curate.DomainRelabelReport, asJSON bool) error {
	if asJSON {
		b, err := json.Marshal(rep)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, string(b))
		return err
	}
	_, err := fmt.Fprintf(out, "relabel-domain: dry_run=%t scanned=%d rule_changes=%d model_candidates=%d model_batches=%d model_changes=%d total=%d to_life=%d to_health=%d applied=%t mapping=%s\n",
		rep.DryRun, rep.Scanned, rep.RuleChanges, rep.ModelCandidates, rep.ModelBatches, rep.ModelChanges, rep.TotalChanges, rep.ToLife, rep.ToHealth, rep.Applied, rep.MappingPath)
	return err
}
