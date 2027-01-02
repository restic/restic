package main

import (
	"context"
	"encoding/json"
	"math"
	"path"
	"reflect"

	"github.com/restic/restic/internal/data"
	"github.com/restic/restic/internal/debug"
	"github.com/restic/restic/internal/errors"
	"github.com/restic/restic/internal/global"
	"github.com/restic/restic/internal/restic"
	"github.com/restic/restic/internal/ui"
	"github.com/restic/restic/internal/ui/progress"
	"github.com/restic/restic/internal/ui/quote"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

func newDiffCommand(globalOptions *global.Options) *cobra.Command {
	var opts DiffOptions

	cmd := &cobra.Command{
		Use: `diff [flags] snapshotID snapshotID
         diff --diff-hosts A-host B-host
         diff --set-a-snapshot sn1 [sn2 ...] [--set-b-snapshot sn3 [sn4 ...]]`,
		Short: "Show differences between two snapshots, two hosts or two snapshot-sets",
		Long: `
Version 1 of "diff" command shows differences from the first to the second snapshot. The
first characters in each line display what has happened to a particular file or
directory:

* +  The item was added
* -  The item was removed
* U  The metadata (access mode, timestamps, ...) for the item was updated
* M  The file's content was modified
* T  The type was changed, e.g. a file was made a symlink
* ?  Bitrot detected: The file's content has changed but all metadata is the same

Metadata comparison will likely not work if a backup was created using the
'--ignore-inode' or '--ignore-ctime' option.

To only compare files in specific subfolders, you can use the
"snapshotID:subfolder" syntax, where "subfolder" is a path within the
snapshot tree as shown by "restic ls".

Version 2 of the diff command show the differences and commonalities between
two hosts in the same repository.

Version 3 of the diff command show the differences and commonalities between
two sets of snapshots in the same repository. If '--set-b-snapshot' is omitted,
'--set-b-snapshot' is the set to the rest of the repository

EXIT STATUS
===========

Exit status is 0 if the command was successful.
Exit status is 1 if there was any error.
Exit status is 10 if the repository does not exist.
Exit status is 11 if the repository is already locked.
Exit status is 12 if the password is incorrect.
`,
		GroupID:           cmdGroupDefault,
		DisableAutoGenTag: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runDiff(cmd.Context(), opts, *globalOptions, args, globalOptions.Term)
		},
	}

	opts.AddFlags(cmd.Flags())
	return cmd
}

// DiffOptions collects all options for the diff command.
type DiffOptions struct {
	ShowMetadata bool
	setASlice    []string
	setBSlice    []string
	diffHosts    bool
	data.SnapshotFilter
}

func (opts *DiffOptions) AddFlags(f *pflag.FlagSet) {
	f.BoolVar(&opts.ShowMetadata, "metadata", false, "print changes in metadata")
	f.StringSliceVarP(&opts.setASlice, "set-a-snapshot", "A", []string{}, "use for snapshot set A comparison")
	f.StringSliceVarP(&opts.setBSlice, "set-b-snapshot", "B", []string{}, "use for snapshot set B comparison")
	f.BoolVar(&opts.diffHosts, "diff-hosts", false, "show differences between 2 hosts in repository")
	initMultiSnapshotFilter(f, &opts.SnapshotFilter, false)
}

func loadSnapshot(ctx context.Context, be restic.Lister, repo restic.LoaderUnpacked, desc string) (*data.Snapshot, string, error) {
	sn, subfolder, err := data.FindSnapshot(ctx, be, repo, desc)
	if err != nil {
		return nil, "", errors.Fatalf("%s", err)
	}
	return sn, subfolder, err
}

// Comparer collects all things needed to compare two snapshots.
type Comparer struct {
	repo        restic.BlobLoader
	opts        DiffOptions
	printChange func(change *Change)
	printError  func(string, ...any)
}

type Change struct {
	MessageType string `json:"message_type"` // "change"
	Path        string `json:"path"`
	Modifier    string `json:"modifier"`
}

func NewChange(path string, mode string) *Change {
	return &Change{MessageType: "change", Path: path, Modifier: mode}
}

func printTextDiffChange(S func(string, ...any), change *Change) {
	S("%-5s%v", change.Modifier, quote.String(change.Path))
}

// DiffStat collects stats for all types of items.
type DiffStat struct {
	Files     int    `json:"files"`
	Dirs      int    `json:"dirs"`
	Others    int    `json:"others"`
	DataBlobs int    `json:"data_blobs"`
	TreeBlobs int    `json:"tree_blobs"`
	Bytes     uint64 `json:"bytes"`
}

// Add adds stats information for node to s.
func (s *DiffStat) Add(node *data.Node) {
	if node == nil {
		return
	}

	switch node.Type {
	case data.NodeTypeFile:
		s.Files++
	case data.NodeTypeDir:
		s.Dirs++
	default:
		s.Others++
	}
}

// addBlobs adds the blobs of node to s.
func addBlobs(bs restic.AssociatedBlobSet, node *data.Node) {
	if node == nil {
		return
	}

	switch node.Type {
	case data.NodeTypeFile:
		for _, blob := range node.Content {
			h := restic.BlobHandle{
				ID:   blob,
				Type: restic.DataBlob,
			}
			bs.Insert(h)
		}
	case data.NodeTypeDir:
		h := restic.BlobHandle{
			ID:   *node.Subtree,
			Type: restic.TreeBlob,
		}
		bs.Insert(h)
	}
}

type DiffStatsContainer struct {
	MessageType                          string                   `json:"message_type"` // "statistics"
	SourceSnapshot                       string                   `json:"source_snapshot"`
	TargetSnapshot                       string                   `json:"target_snapshot"`
	ChangedFiles                         int                      `json:"changed_files"`
	Added                                DiffStat                 `json:"added"`
	Removed                              DiffStat                 `json:"removed"`
	BlobsBefore, BlobsAfter, BlobsCommon restic.AssociatedBlobSet `json:"-"`
}

// updateBlobs updates the blob counters in the stats struct.
func updateBlobs(repo restic.Loader, blobs restic.AssociatedBlobSet, stats *DiffStat, printError func(string, ...any)) {
	for h := range blobs.Keys() {
		switch h.Type {
		case restic.DataBlob:
			stats.DataBlobs++
		case restic.TreeBlob:
			stats.TreeBlobs++
		}

		size, found := repo.LookupBlobSize(h)
		if !found {
			printError("unable to find blob size for %v", h)
			continue
		}

		stats.Bytes += uint64(size)
	}
}

func (c *Comparer) printDir(ctx context.Context, mode string, stats *DiffStat, blobs restic.AssociatedBlobSet, prefix string, id restic.ID) error {
	debug.Log("print %v tree %v", mode, id)
	tree, err := data.LoadTree(ctx, c.repo, id)
	if err != nil {
		return err
	}

	for item := range tree {
		if item.Error != nil {
			return item.Error
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		node := item.Node
		name := path.Join(prefix, node.Name)
		if node.Type == data.NodeTypeDir {
			name += "/"
		}
		c.printChange(NewChange(name, mode))
		stats.Add(node)
		addBlobs(blobs, node)

		if node.Type == data.NodeTypeDir {
			err := c.printDir(ctx, mode, stats, blobs, name, *node.Subtree)
			if err != nil && err != context.Canceled {
				c.printError("error: %v", err)
			}
		}
	}

	return ctx.Err()
}

func (c *Comparer) collectDir(ctx context.Context, blobs restic.AssociatedBlobSet, id restic.ID) error {
	debug.Log("print tree %v", id)
	tree, err := data.LoadTree(ctx, c.repo, id)
	if err != nil {
		return err
	}

	for item := range tree {
		if item.Error != nil {
			return item.Error
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}

		node := item.Node
		addBlobs(blobs, node)

		if node.Type == data.NodeTypeDir {
			err := c.collectDir(ctx, blobs, *node.Subtree)
			if err != nil && err != context.Canceled {
				c.printError("error: %v", err)
			}
		}
	}

	return ctx.Err()
}

func (c *Comparer) diffTree(ctx context.Context, stats *DiffStatsContainer, prefix string, id1, id2 restic.ID) error {
	debug.Log("diffing %v to %v", id1, id2)
	tree1, err := data.LoadTree(ctx, c.repo, id1)
	if err != nil {
		return err
	}

	tree2, err := data.LoadTree(ctx, c.repo, id2)
	if err != nil {
		return err
	}

	for dt := range data.DualTreeIterator(tree1, tree2) {
		if dt.Error != nil {
			return dt.Error
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}

		node1 := dt.Tree1
		node2 := dt.Tree2

		var name string
		if node1 != nil {
			name = node1.Name
		} else {
			name = node2.Name
		}

		addBlobs(stats.BlobsBefore, node1)
		addBlobs(stats.BlobsAfter, node2)

		switch {
		case node1 != nil && node2 != nil:
			name := path.Join(prefix, name)
			mod := ""

			if node1.Type != node2.Type {
				mod += "T"
			}

			if node2.Type == data.NodeTypeDir {
				name += "/"
			}

			if node1.Type == data.NodeTypeFile &&
				node2.Type == data.NodeTypeFile &&
				!reflect.DeepEqual(node1.Content, node2.Content) {
				mod += "M"
				stats.ChangedFiles++

				node1NilContent := *node1
				node2NilContent := *node2
				node1NilContent.Content = nil
				node2NilContent.Content = nil
				// the bitrot detection may not work if `backup --ignore-inode` or `--ignore-ctime` were used
				if node1NilContent.Equals(node2NilContent) {
					// probable bitrot detected
					mod += "?"
				}
			} else if c.opts.ShowMetadata && !node1.Equals(*node2) {
				mod += "U"
			}

			if mod != "" {
				c.printChange(NewChange(name, mod))
			}

			if node1.Type == data.NodeTypeDir && node2.Type == data.NodeTypeDir {
				var err error
				if (*node1.Subtree).Equal(*node2.Subtree) {
					err = c.collectDir(ctx, stats.BlobsCommon, *node1.Subtree)
				} else {
					err = c.diffTree(ctx, stats, name, *node1.Subtree, *node2.Subtree)
				}
				if err != nil && err != context.Canceled {
					c.printError("error: %v", err)
				}
			}
		case node1 != nil && node2 == nil:
			prefix := path.Join(prefix, name)
			if node1.Type == data.NodeTypeDir {
				prefix += "/"
			}
			c.printChange(NewChange(prefix, "-"))
			stats.Removed.Add(node1)

			if node1.Type == data.NodeTypeDir {
				err := c.printDir(ctx, "-", &stats.Removed, stats.BlobsBefore, prefix, *node1.Subtree)
				if err != nil && err != context.Canceled {
					c.printError("error: %v", err)
				}
			}
		case node1 == nil && node2 != nil:
			prefix := path.Join(prefix, name)
			if node2.Type == data.NodeTypeDir {
				prefix += "/"
			}
			c.printChange(NewChange(prefix, "+"))
			stats.Added.Add(node2)

			if node2.Type == data.NodeTypeDir {
				err := c.printDir(ctx, "+", &stats.Added, stats.BlobsAfter, prefix, *node2.Subtree)
				if err != nil && err != context.Canceled {
					c.printError("error: %v", err)
				}
			}
		}
	}

	return ctx.Err()
}

type percentages struct {
	CommonPercent     float64 `json:"shared"`
	ExclusiveAPercent float64 `json:"exclusive_a"`
	ExclusiveBPercent float64 `json:"exclusive_b"`
	UniqueAPercent    float64 `json:"unique_a"`
	UniqueBPercent    float64 `json:"unique_b"`
}

type setInfo struct {
	TreeCount          int    `json:"tree_count"`
	TreeSizeCompressed uint64 `json:"tree_compressed_size"`
	DataCount          int    `json:"data_count"`
	DataSizeCompressed uint64 `json:"data_compressed_size"`
	AllCount           int    `json:"count"`
	AllSize            uint64 `json:"compressed_size"`
}

type outputJSON struct {
	MessageType string      `json:"message_type"` // "set_differences"
	AHost       string      `json:"a_host,omitempty"`
	BHost       string      `json:"b_host,omitempty"`
	ASnapshots  []restic.ID `json:"a_snapshots"`
	BSnapshots  []restic.ID `json:"b_snapshots"`
	ASet        setInfo     `json:"a_set"`
	BSet        setInfo     `json:"b_set"`
	Common      setInfo     `json:"common"`
	AUnionB     setInfo     `json:"a_union_b"`
	AOnly       setInfo     `json:"a_only"`
	BOnly       setInfo     `json:"b_only"`
	Percentages percentages `json:"percentages"`
}

// calcStats sums up the data for one set group
func calcStats(set restic.AssociatedBlobSet, repo restic.Repository, r *setInfo,
) error {
	for blobHandle := range set.Keys() {
		pbs := repo.LookupBlob(blobHandle)
		if len(pbs) == 0 {
			return errors.Fatalf("blob %v not found", blobHandle)
		}
		switch blobHandle.Type {
		case restic.TreeBlob:
			r.TreeCount++
			r.TreeSizeCompressed += uint64(pbs[0].CiphertextLength())
		case restic.DataBlob:
			r.DataCount++
			r.DataSizeCompressed += uint64(pbs[0].CiphertextLength())
		default:
			return errors.Fatalf("blob type %v is unknown", blobHandle.Type)
		}
	}
	r.AllCount = r.TreeCount + r.DataCount
	r.AllSize = r.TreeSizeCompressed + r.DataSizeCompressed

	return nil
}

// calculateIntersectionAndUnion calculates named sets without generating any
// intermediate sets. Only the sums and sizes are retained.
func calculateIntersectionAndUnion(
	repo restic.Repository,
	ASet, BSet restic.AssociatedBlobSet,
	summary *outputJSON,
) error {
	r := &summary.Common
	var small, large restic.AssociatedBlobSet

	small = ASet
	large = BSet
	if ASet.Len() > BSet.Len() {
		small, large = large, small
	}

	// calculate A ∩ B
	for blobHandle := range small.Keys() {
		if large.Has(blobHandle) {
			pbs := repo.LookupBlob(blobHandle)
			if len(pbs) == 0 {
				return errors.Fatalf("blob %v not found", blobHandle)
			}
			switch blobHandle.Type {
			case restic.TreeBlob:
				r.TreeCount++
				r.TreeSizeCompressed += uint64(pbs[0].CiphertextLength())
			case restic.DataBlob:
				r.DataCount++
				r.DataSizeCompressed += uint64(pbs[0].CiphertextLength())
			default:
				return errors.Fatalf("blob type %v is unknown", blobHandle.Type)
			}
		}
	}
	r.AllCount = r.TreeCount + r.DataCount
	r.AllSize = r.TreeSizeCompressed + r.DataSizeCompressed

	// calculate A ∪ B
	large = ASet
	small = BSet
	summary.AUnionB = summary.ASet
	// take over the summary of the larger set, so we have only to deal with the  smaller set
	if ASet.Len() < BSet.Len() {
		large, small = small, large
		summary.AUnionB = summary.BSet
	}

	r = &summary.AUnionB
	// calculate A ∪ B
	for blobHandle := range small.Keys() {
		// don't count twice
		if large.Has(blobHandle) {
			continue
		}

		pbs := repo.LookupBlob(blobHandle)
		if len(pbs) == 0 {
			return errors.Fatalf("blob %v not found", blobHandle)
		}
		switch blobHandle.Type {
		case restic.TreeBlob:
			r.TreeCount++
			r.TreeSizeCompressed += uint64(pbs[0].CiphertextLength())
		case restic.DataBlob:
			r.DataCount++
			r.DataSizeCompressed += uint64(pbs[0].CiphertextLength())
		default:
			return errors.Fatalf("blob type %v is unknown", blobHandle.Type)
		}
	}
	r.AllCount = r.TreeCount + r.DataCount
	r.AllSize = r.TreeSizeCompressed + r.DataSizeCompressed

	return nil
}

// calculateExclusive calculates ASet minus BSet without generating any
// intermediate sets. Only the sums and sizes are retained.
func calculateExclusive(
	repo restic.Repository,
	ASet, BSet restic.AssociatedBlobSet,
	set *setInfo,
) error {
	// calculate A ∖ B
	for blobHandle := range ASet.Keys() {
		if BSet.Has(blobHandle) {
			continue
		}

		pbs := repo.LookupBlob(blobHandle)
		if len(pbs) == 0 {
			return errors.Fatalf("blob %v not found", blobHandle)
		}
		switch blobHandle.Type {
		case restic.TreeBlob:
			set.TreeCount++
			set.TreeSizeCompressed += uint64(pbs[0].CiphertextLength())
		case restic.DataBlob:
			set.DataCount++
			set.DataSizeCompressed += uint64(pbs[0].CiphertextLength())
		default:
			return errors.Fatalf("blob type %v is unknown", blobHandle.Type)
		}
	}
	set.AllCount = set.TreeCount + set.DataCount
	set.AllSize = set.TreeSizeCompressed + set.DataSizeCompressed

	return nil
}

// calculateSummary fills the struct "summary" with values from the 6 "setInfo" elements
// only ASet and BSet are materialized, the rest of the sets are calculated
// by iterating over ASet/BSet and checking the other set for exclusion or inclusion
func calculateSummary(
	repo restic.Repository,
	ASnapshots, BSnapshots restic.IDs,
	ASet, BSet restic.AssociatedBlobSet,
) (summary outputJSON, err error) {
	summary = outputJSON{
		MessageType: "set_differences",
		ASnapshots:  ASnapshots,
		BSnapshots:  BSnapshots,
	}

	err = calcStats(ASet, repo, &summary.ASet)
	if err != nil {
		return summary, err
	}
	err = calcStats(BSet, repo, &summary.BSet)
	if err != nil {
		return summary, err
	}

	// A ∩ B. A ∪ B.
	err = calculateIntersectionAndUnion(repo, ASet, BSet, &summary)
	if err != nil {
		return summary, err
	}

	// A ∖ B. B ∖ A.
	err = calculateExclusive(repo, ASet, BSet, &summary.AOnly)
	if err != nil {
		return summary, err
	}
	err = calculateExclusive(repo, BSet, ASet, &summary.BOnly)
	if err != nil {
		return summary, err
	}

	// calculate percentages
	r := &summary.Percentages
	r.CommonPercent = math.Round(1000.0*float64(summary.Common.AllSize)/float64(summary.AUnionB.AllSize)) / 10.0
	r.ExclusiveAPercent = math.Round(1000.0*float64(summary.AOnly.AllSize)/float64(summary.AUnionB.AllSize)) / 10.0
	r.ExclusiveBPercent = math.Round(1000.0*float64(summary.BOnly.AllSize)/float64(summary.AUnionB.AllSize)) / 10.0
	r.UniqueAPercent = math.Round(1000.0*float64(summary.AOnly.AllSize)/float64(summary.ASet.AllSize)) / 10.0
	r.UniqueBPercent = math.Round(1000.0*float64(summary.BOnly.AllSize)/float64(summary.BSet.AllSize)) / 10.0

	return summary, nil
}

// printSetResult - text mode output for one set
func printSetResult(header string, set setInfo, printer restic.Printer) {
	printer.P("%-6s %-4s  %7d   %12s", header, "tree",
		set.TreeCount, ui.FormatBytes(set.TreeSizeCompressed))
	printer.P("%-6s %-4s  %7d   %12s", header, "data",
		set.DataCount, ui.FormatBytes(set.DataSizeCompressed))
	printer.P("%-6s %-4s  %7d   %12s\n\n", header, "all",
		set.AllCount, ui.FormatBytes(set.AllSize))
}

// printStats generates text mode output
func printStats(summary outputJSON, printer restic.Printer) {
	printer.P("%-6s %-4s  %7s   %12s", "set", "type", "count", "on disk")
	printSetResult("A", summary.ASet, printer)
	printSetResult("B", summary.BSet, printer)
	printSetResult("A ∩ B", summary.Common, printer)
	printSetResult("A ∪ B", summary.AUnionB, printer)
	printSetResult("A ∖ B", summary.AOnly, printer)
	printSetResult("B ∖ A", summary.BOnly, printer)

	// calculate percentages
	r := summary.Percentages
	printer.P("size(A ∩ B) / size(A ∪ B) %4.1f%% - how much is shared", r.CommonPercent)
	printer.P("size(A ∖ B) / size(A ∪ B) %4.1f%% - how much is exclusive to A", r.ExclusiveAPercent)
	printer.P("size(B ∖ A) / size(A ∪ B) %4.1f%% - how much is exclusive to B", r.ExclusiveBPercent)
	printer.P("size(A ∖ B) / size(A)     %4.1f%% - %% of A is unique to it", r.UniqueAPercent)
	printer.P("size(B ∖ A) / size(B)     %4.1f%% - %% of B is unique to it", r.UniqueBPercent)
}

// hostData: compare two different host snapshots in the same repository and
// find commonality and differences. Only data blobs are checked for commonality.
// No attempt is made to translate the common data blobs back to pathnames.
func hostData(
	ctx context.Context,
	opts DiffOptions,
	repo restic.Repository,
	be restic.Lister,
	leftHost string,
	rightHost string,
) (restic.IDs, restic.IDs, restic.IDs, restic.IDs, error) {

	treesLeft, snapshotsLeft, err := gatherHostData(ctx, repo, leftHost, opts, be)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	treesRight, snapshotsRight, err := gatherHostData(ctx, repo, rightHost, opts, be)
	if err != nil {
		return nil, nil, nil, nil, err
	}

	return treesLeft, treesRight, snapshotsLeft, snapshotsRight, nil
}

// gatherHostData collects data for one host using 'hostFilter.FindAll()'
func gatherHostData(
	ctx context.Context,
	repo restic.Repository,
	hostname string,
	opts DiffOptions,
	be restic.Lister,
) (restic.IDs, restic.IDs, error) {

	hostFilter := &data.SnapshotFilter{
		Hosts: []string{hostname},
		Tags:  opts.SnapshotFilter.Tags,
		Paths: opts.SnapshotFilter.Paths,
	}

	trees := restic.IDs{}
	snapshots := restic.IDs{}
	err := hostFilter.FindAll(ctx, be, repo, nil, func(_ string, sn *data.Snapshot, err error) error {
		if err != nil {
			return err
		}
		trees = append(trees, *sn.Tree)
		snapshots = append(snapshots, *sn.ID())
		return nil
	})

	return trees, snapshots, err
}

// calculateSets creates the necessary data to compare two snapshot sets -
// or compare with the rest of the repository
func calculateSets(ctx context.Context, repo restic.Repository, be restic.Lister, opts DiffOptions,
) (restic.IDs, restic.IDs, restic.IDs, restic.IDs, error) {
	ATrees := restic.IDs{}
	BTrees := restic.IDs{}
	ASnapshots := restic.IDs{}
	BSnapshots := restic.IDs{}
	emptyFilter := &data.SnapshotFilter{}
	ASet := restic.NewIDSet()
	var err error

	err = emptyFilter.FindAll(ctx, be, repo, opts.setASlice, func(_ string, sn *data.Snapshot, err error) error {
		if err != nil {
			return err
		}

		ATrees = append(ATrees, *sn.Tree)
		ASet.Insert(*sn.ID())
		ASnapshots = append(ASnapshots, *sn.ID())
		return nil
	})
	if err != nil {
		return nil, nil, nil, nil, err
	}

	if len(opts.setBSlice) > 0 {
		err = emptyFilter.FindAll(ctx, be, repo, opts.setBSlice, func(_ string, sn *data.Snapshot, err error) error {
			if err != nil {
				return err
			}

			BTrees = append(BTrees, *sn.Tree)
			BSnapshots = append(BSnapshots, *sn.ID())
			return nil
		})
	} else {
		err = data.ForAllSnapshots(ctx, be, repo, ASet, func(_ restic.ID, sn *data.Snapshot, err error) error {
			if err != nil {
				return err
			}

			BTrees = append(BTrees, *sn.Tree)
			BSnapshots = append(BSnapshots, *sn.ID())
			return nil
		})
	}
	return ATrees, BTrees, ASnapshots, BSnapshots, err
}

// runSetDifferences is the main driver for calculating difference sets
func runSetDifferences(ctx context.Context, opts DiffOptions, gopts global.Options, args []string, term ui.Terminal) error {
	printer := progress.NewTerminalPrinter(gopts.JSON, gopts.Verbosity, term)

	ctx, repo, unlock, err := openWithReadLock(ctx, gopts, gopts.NoLock, printer)
	if err != nil {
		return err
	}
	defer unlock()

	// cache snapshots listing
	be, err := restic.MemorizeList(ctx, repo, restic.SnapshotFile)
	if err != nil {
		return err
	}

	// load master index
	if err = repo.LoadIndex(ctx, printer); err != nil {
		return err
	}

	var ATrees, BTrees, ASnapshots, BSnapshots restic.IDs
	if len(opts.setASlice) > 0 {
		// run through opts.setASlice, gather tree roots
		ATrees, BTrees, ASnapshots, BSnapshots, err = calculateSets(ctx, repo, be, opts)
		if err != nil {
			return err
		}
	} else if opts.diffHosts && len(args) != 2 {
		return errors.Fatalf("specify two host names")
	} else {
		ATrees, BTrees, ASnapshots, BSnapshots, err = hostData(ctx, opts, repo, be, args[0], args[1])
		if err != nil {
			return err
		}
	}

	// gather used blobs for sets "A" and "B"
	// 'blobsASet' and 'blobsBSet' need to me materialized, since membership tests
	// are executed
	blobsASet := repo.NewAssociatedBlobSet()
	bar := printer.NewCounter("snapshots A")
	bar.SetMax(uint64(len(ATrees)))
	defer bar.Done()
	if err = data.FindUsedBlobs(ctx, repo, ATrees, blobsASet, bar); err != nil {
		return err
	}
	bar.Done()

	blobsBSet := repo.NewAssociatedBlobSet()
	bar = printer.NewCounter("snapshots B")
	bar.SetMax(uint64(len(BTrees)))
	defer bar.Done()
	if err = data.FindUsedBlobs(ctx, repo, BTrees, blobsBSet, bar); err != nil {
		return err
	}
	bar.Done()

	summary, err := calculateSummary(repo, ASnapshots, BSnapshots, blobsASet, blobsBSet)
	if err != nil {
		return err
	}

	if opts.diffHosts {
		summary.AHost = args[0]
		summary.BHost = args[1]
	}

	if gopts.JSON {
		return json.NewEncoder(gopts.Term.OutputWriter()).Encode(summary)
	}

	printStats(summary, printer)
	return nil
}

func runDiff(ctx context.Context, opts DiffOptions, gopts global.Options, args []string, term ui.Terminal) error {
	if len(opts.setASlice) == 0 && len(opts.setBSlice) > 0 {
		return errors.Fatalf("--set-b-snapshots cannot be used unless --set-a-snapshots is used")
	} else if opts.diffHosts && len(opts.setASlice) > 0 {
		return errors.Fatalf("you cannot specify --diff-hosts and --set-a-snapshots together")
	} else if len(opts.setASlice) > 0 || opts.diffHosts {
		return runSetDifferences(ctx, opts, gopts, args, term)
	} else if len(args) != 2 {
		return errors.Fatalf("specify two snapshot IDs")
	}

	printer := progress.NewTerminalPrinter(gopts.JSON, gopts.Verbosity, term)

	ctx, repo, unlock, err := openWithReadLock(ctx, gopts, gopts.NoLock, printer)
	if err != nil {
		return err
	}
	defer unlock()

	// cache snapshots listing
	be, err := restic.MemorizeList(ctx, repo, restic.SnapshotFile)
	if err != nil {
		return err
	}
	sn1, subfolder1, err := loadSnapshot(ctx, be, repo, args[0])
	if err != nil {
		return err
	}

	sn2, subfolder2, err := loadSnapshot(ctx, be, repo, args[1])
	if err != nil {
		return err
	}

	if !gopts.JSON {
		printer.P("comparing snapshot %v to %v:\n\n", sn1.ID().Str(), sn2.ID().Str())
	}
	if err = repo.LoadIndex(ctx, printer); err != nil {
		return err
	}

	if sn1.Tree == nil {
		return errors.Errorf("snapshot %v has nil tree", sn1.ID().Str())
	}

	if sn2.Tree == nil {
		return errors.Errorf("snapshot %v has nil tree", sn2.ID().Str())
	}

	sn1.Tree, err = data.FindTreeDirectory(ctx, repo, sn1.Tree, subfolder1)
	if err != nil {
		return err
	}

	sn2.Tree, err = data.FindTreeDirectory(ctx, repo, sn2.Tree, subfolder2)
	if err != nil {
		return err
	}

	c := &Comparer{
		repo:       repo,
		opts:       opts,
		printError: printer.E,
		printChange: func(change *Change) {
			printTextDiffChange(printer.S, change)
		},
	}

	if gopts.JSON {
		enc := json.NewEncoder(gopts.Term.OutputWriter())
		c.printChange = func(change *Change) {
			err := enc.Encode(change)
			if err != nil {
				printer.E("JSON encode failed: %v", err)
			}
		}
	}

	if gopts.Quiet {
		c.printChange = func(_ *Change) {}
	}

	stats := &DiffStatsContainer{
		MessageType:    "statistics",
		SourceSnapshot: args[0],
		TargetSnapshot: args[1],
		BlobsBefore:    repo.NewAssociatedBlobSet(),
		BlobsAfter:     repo.NewAssociatedBlobSet(),
		BlobsCommon:    repo.NewAssociatedBlobSet(),
	}
	stats.BlobsBefore.Insert(restic.BlobHandle{Type: restic.TreeBlob, ID: *sn1.Tree})
	stats.BlobsAfter.Insert(restic.BlobHandle{Type: restic.TreeBlob, ID: *sn2.Tree})

	err = c.diffTree(ctx, stats, "/", *sn1.Tree, *sn2.Tree)
	if err != nil {
		return err
	}

	both := stats.BlobsBefore.Intersect(stats.BlobsAfter)
	updateBlobs(repo, stats.BlobsBefore.Sub(both).Sub(stats.BlobsCommon), &stats.Removed, printer.E)
	updateBlobs(repo, stats.BlobsAfter.Sub(both).Sub(stats.BlobsCommon), &stats.Added, printer.E)

	if gopts.JSON {
		err := json.NewEncoder(gopts.Term.OutputWriter()).Encode(stats)
		if err != nil {
			printer.E("JSON encode failed: %v", err)
		}
	} else {
		printer.S("")
		printer.S("Files:       %5d new, %5d removed, %5d changed", stats.Added.Files, stats.Removed.Files, stats.ChangedFiles)
		printer.S("Dirs:        %5d new, %5d removed", stats.Added.Dirs, stats.Removed.Dirs)
		printer.S("Others:      %5d new, %5d removed", stats.Added.Others, stats.Removed.Others)
		printer.S("Data Blobs:  %5d new, %5d removed", stats.Added.DataBlobs, stats.Removed.DataBlobs)
		printer.S("Tree Blobs:  %5d new, %5d removed", stats.Added.TreeBlobs, stats.Removed.TreeBlobs)
		printer.S("  Added:   %-5s", ui.FormatBytes(stats.Added.Bytes))
		printer.S("  Removed: %-5s", ui.FormatBytes(stats.Removed.Bytes))
	}

	return nil
}
