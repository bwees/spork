package cli

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/bwees/spork/internal/fork"
	"github.com/bwees/spork/internal/git"
	"github.com/bwees/spork/internal/github"
)

const devVersion = "dev"

func New(version string) *cobra.Command {
	root := &cobra.Command{
		Use:           "spork",
		Short:         "Keep your changes on top of upstream",
		Version:       version,
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.SetOut(os.Stdout)
	root.AddCommand(
		initCommand(version), saveCommand(), statusCommand(), syncCommand(), dropCommand(),
		continueCommand(), abortCommand(), releaseCommand(), ciCommand(),
	)
	return root
}

func open(ctx context.Context, log io.Writer) (*fork.Fork, error) {
	repo, err := git.Open(ctx, ".")
	if err != nil {
		return nil, err
	}
	return fork.New(repo, github.Client{}, log), nil
}

func run(action func(cmd *cobra.Command, f *fork.Fork, args []string) error) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		f, err := open(cmd.Context(), cmd.ErrOrStderr())
		if err != nil {
			return err
		}
		return action(cmd, f, args)
	}
}

func initCommand(version string) *cobra.Command {
	var options fork.InitOptions
	cmd := &cobra.Command{
		Use:   "init [owner/repo]",
		Short: "Set up this fork",
		Args:  cobra.MaximumNArgs(1),
		RunE: run(func(cmd *cobra.Command, f *fork.Fork, args []string) error {
			if len(args) == 1 {
				options.Upstream = args[0]
			}
			options.Version = "main"
			if version != devVersion {
				options.Version = "v" + version
			}
			if err := f.Init(cmd.Context(), options); err != nil {
				return err
			}
			return printStatus(cmd, f)
		}),
	}
	cmd.Flags().StringVar(&options.Follow, "follow", "", "releases, a tag pattern such as 'v*-beta*', or a branch")
	cmd.Flags().StringVar(&options.Base, "base", "", "upstream tag or commit that this fork is built on")
	cmd.Flags().StringVar(&options.Verify, "verify", "", "command that must pass before a sync lands")
	return cmd
}

func saveCommand() *cobra.Command {
	var options fork.SaveOptions
	cmd := &cobra.Command{
		Use:   "save <patch> [path...]",
		Short: "Save your changes in a patch",
		Args:  cobra.MinimumNArgs(1),
		RunE: run(func(cmd *cobra.Command, f *fork.Fork, args []string) error {
			if options.Commits != "" && len(args) > 1 {
				return errors.New("use --commits or paths, not both")
			}
			options.Paths = args[1:]
			if err := f.Save(cmd.Context(), args[0], options); err != nil {
				return err
			}
			cmd.Println("saved", args[0])
			return nil
		}),
	}
	cmd.Flags().StringVarP(&options.Intent, "message", "m", "", "what the patch is for")
	cmd.Flags().StringVar(&options.Commits, "commits", "", "save a commit or a range (a..b) instead of the current files")
	return cmd
}

func statusCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show the base, the patches, and unsaved files",
		Args:  cobra.NoArgs,
		RunE:  run(func(cmd *cobra.Command, f *fork.Fork, _ []string) error { return printStatus(cmd, f) }),
	}
}

func syncCommand() *cobra.Command {
	return verified(&cobra.Command{Use: "sync", Short: "Move your patches to the latest upstream", Args: cobra.NoArgs},
		func(cmd *cobra.Command, f *fork.Fork, _ []string, verify bool) (fork.Result, error) {
			return f.Sync(cmd.Context(), verify)
		})
}

func dropCommand() *cobra.Command {
	return verified(&cobra.Command{Use: "drop <patch>", Short: "Remove a patch and its changes", Args: cobra.ExactArgs(1)},
		func(cmd *cobra.Command, f *fork.Fork, args []string, verify bool) (fork.Result, error) {
			return f.Drop(cmd.Context(), args[0], verify)
		})
}

func continueCommand() *cobra.Command {
	return verified(&cobra.Command{Use: "continue", Short: "Continue after you fix a conflict", Args: cobra.NoArgs},
		func(cmd *cobra.Command, f *fork.Fork, _ []string, verify bool) (fork.Result, error) {
			return f.Continue(cmd.Context(), verify)
		})
}

func verified(cmd *cobra.Command, action func(*cobra.Command, *fork.Fork, []string, bool) (fork.Result, error)) *cobra.Command {
	noVerify := cmd.Flags().Bool("no-verify", false, "do not run the verify command")
	cmd.RunE = run(func(cmd *cobra.Command, f *fork.Fork, args []string) error {
		result, err := action(cmd, f, args, !*noVerify)
		return report(cmd, result, err)
	})
	return cmd
}

func abortCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "abort",
		Short: "Stop the current operation",
		Args:  cobra.NoArgs,
		RunE:  run(func(cmd *cobra.Command, f *fork.Fork, _ []string) error { return f.Abort(cmd.Context()) }),
	}
}

func releaseCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "release",
		Short: "Push the next release tag, such as v1.4.1.2",
		Args:  cobra.NoArgs,
		RunE: run(func(cmd *cobra.Command, f *fork.Fork, _ []string) error {
			tag, created, err := f.Release(cmd.Context())
			if err != nil {
				return err
			}
			if !created {
				cmd.Println("already released as", tag)
				return nil
			}
			cmd.Println("released", tag)
			return nil
		}),
	}
}

func ciCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "ci",
		Short: "Sync, push, and release in GitHub Actions",
		Args:  cobra.NoArgs,
		RunE: run(func(cmd *cobra.Command, f *fork.Fork, _ []string) error {
			runner := fork.Runner{
				Repo:   os.Getenv("GITHUB_REPOSITORY"),
				Branch: os.Getenv("GITHUB_REF_NAME"),
				Token:  os.Getenv("GH_TOKEN"),
			}
			if runner.Repo == "" || runner.Branch == "" || runner.Token == "" {
				return errors.New("GITHUB_REPOSITORY, GITHUB_REF_NAME, and GH_TOKEN must be set")
			}
			return f.CI(cmd.Context(), runner)
		}),
	}
}

func report(cmd *cobra.Command, result fork.Result, err error) error {
	if err != nil {
		return err
	}
	for _, id := range result.Removed {
		cmd.Printf("removed %s: upstream %s has the same change\n", id, result.Point)
	}
	if result.Landed {
		cmd.Printf("now on %s\n", result.Point)
	} else {
		cmd.Printf("up to date on %s\n", result.Point)
	}
	return nil
}

func printStatus(cmd *cobra.Command, f *fork.Fork) error {
	status, err := f.Status(cmd.Context())
	if err != nil {
		return err
	}
	cmd.Printf("upstream  %s (%s)\n", status.Config.Upstream, status.Config.Follow)
	cmd.Printf("base      %s\n", status.Lock.Point)
	cmd.Printf("latest    %s\n", status.Latest)
	cmd.Printf("patches   %s\n", orNone(strings.Join(status.Lock.Patches, ", ")))
	cmd.Printf("unsaved   %s\n", orNone(strings.Join(status.Unsaved, "\n          ")))
	return nil
}

func orNone(value string) string {
	if value == "" {
		return "none"
	}
	return value
}
