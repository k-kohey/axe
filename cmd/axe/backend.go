package main

import (
	"github.com/k-kohey/axe/internal/platform"
	"github.com/k-kohey/axe/internal/preview"
	"github.com/k-kohey/axe/internal/preview/report"
	"github.com/k-kohey/axe/internal/preview/web"
	"github.com/k-kohey/axe/internal/view"
)

// backend does what the commands ask for. Tests replace its parts to see what becomes of the flags.
var backend = struct {
	run    func(preview.RunOptions) error
	serve  func(preview.Options) error
	web    func(web.Options) error
	build  func(preview.ProjectConfig) error
	report func(report.ReportOptions) error

	viewTree        func(app string, depth int, frontmost bool, device string) (view.TreeOutput, error)
	viewDetail      func(app, address, swiftUI, device string) (view.DetailOutput, error)
	viewInteractive func(app, device string) error

	simctl    platform.SimctlRunner
	processes platform.ProcessLister
}{
	preview.Run, preview.RunServe, web.Run, preview.RunBuild, report.RunReport,
	view.RunTree, view.RunDetail, view.RunInteractive,
	&platform.RealSimctlRunner{}, &platform.RealProcessLister{},
}
