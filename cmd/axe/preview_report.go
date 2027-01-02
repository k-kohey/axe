package main

import (
	"fmt"
	"time"

	"github.com/k-kohey/axe/internal/platform"
	"github.com/k-kohey/axe/internal/preview/report"
	"github.com/spf13/cobra"
)

var (
	reportAffected, reportBaseline string
	reportOutput                   string
	reportWait                     time.Duration
	reportFormat                   string
	reportConcurrency              int
	reportReuseBuild               bool
	reportFresh                    bool
)

var previewReportCmd = &cobra.Command{
	Use:   "report [file.swift...]",
	Short: "Capture screenshots of all #Preview blocks in the given Swift files",
	Long: `Capture screenshots for each #Preview block found in the specified Swift source files.

	Use --affected-by REV without files to select the previews of the app via the Index Store.
	If none is affected, only --format json writes a report, which is empty.
	Use --format json to write previews.json and PNG assets for CI.

	When --output is a directory, each screenshot is saved as <basename>--preview-<index>.png.
	When --output is a file path (has extension), exactly one preview across all files is required.
	When --format=md or --format=html, --output must be a directory. The command writes:
	  - axe_swiftui_preview_report.md (or .html)
	  - axe_swiftui_preview_report_assets/*.png

	A simulator that does not answer for 10 minutes is not used again. The previews
	that are missing because of it count as failures.

	Examples:
	  axe preview report Sources/FooView.swift --output ./screenshots/
	  axe preview report Sources/FooView.swift --output ./out.png
	  axe preview report Sources/FooView.swift Sources/BarView.swift --output ./screenshots/
	  axe preview report Sources/FooView.swift Sources/BarView.swift --format md --output ./preview-report
	  axe preview report Sources/FooView.swift Sources/BarView.swift --format html --output ./preview-report`,
	Args: func(cmd *cobra.Command, args []string) error {
		if reportAffected == "" {
			return cobra.MinimumNArgs(1)(cmd, args)
		}
		return cobra.NoArgs(cmd, args)
	},
	RunE: func(cmd *cobra.Command, args []string) error {
		pc, err := resolveProjectConfig()
		if err != nil {
			return err
		}
		// Several simulators cannot all be the one of --device. DEVICE in .axerc is only a default,
		// which a report on several simulators does without.
		concurrency := reportConcurrency
		if previewDevice != "" {
			if concurrency > 1 {
				return fmt.Errorf("--device and --concurrency %d are mutually exclusive: --device names one simulator", concurrency)
			}
			concurrency = 1
		}

		if reportOutput == "" {
			return fmt.Errorf("--output is required")
		}

		if err := platform.CheckIDBCompanion(); err != nil {
			return err
		}
		data, err := loadPreviewData()
		if err != nil {
			return err
		}

		return backend.report(report.ReportOptions{
			Files:        args,
			AffectedBy:   reportAffected,
			Baseline:     reportBaseline,
			Output:       reportOutput,
			RenderDelay:  reportWait,
			Format:       reportFormat,
			PC:           pc,
			Device:       resolveDevice(),
			Concurrency:  concurrency,
			ReuseBuild:   reportReuseBuild,
			NetworkRules: data.networkRules,
			StoredValues: data.storedValues,
			Reuse:        simulatorReuse(reportFresh),
		})
	},
}

func init() {
	previewReportCmd.Flags().StringVarP(&reportOutput, "output", "o", "", "output path (png: directory or file, other formats: directory)")
	previewReportCmd.Flags().DurationVar(&reportWait, "wait", 10*time.Second, "rendering delay before screenshot capture")
	previewReportCmd.Flags().StringVar(&reportFormat, "format", "png", "output format: png, md, html, or json")
	previewReportCmd.Flags().IntVarP(&reportConcurrency, "concurrency", "j", 0,
		"max parallel simulators (0 = auto, which is 1 with --device)")
	previewReportCmd.Flags().BoolVar(&reportReuseBuild, "reuse-build", false,
		"skip xcodebuild and reuse artifacts from a previous build (later source changes are not shown)")
	previewReportCmd.Flags().StringVar(&reportAffected, "affected-by", "", "capture previews affected by changes since a Git revision (instead of file arguments)")
	previewReportCmd.Flags().StringVar(&reportBaseline, "baseline", "", "compare against a JSON report directory; list only changed or new previews (json only)")
	// Screenshots are compared with each other, so they start from the same state as far as possible.
	addFreshFlag(previewReportCmd, &reportFresh, true)
	addAppFlags(previewReportCmd)
	addDeviceFlag(previewReportCmd)
	previewCmd.AddCommand(previewReportCmd)
}
