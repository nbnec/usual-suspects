// The media pipeline view's one extension point. A public build has no add-on.
package main

import (
	"net/http"

	"gioui.org/layout"
)

// pipeAddon is an optional part of the media pipeline view, set in init() by a file built with the tag "owner".
// The zero value means no add-on: the view shows Status and Upload queue only.
type pipeAddon struct {
	Poll   func(cl *http.Client, p *pipeline)                             // each 5-s cycle, before slowFiles; may set p.Extra
	Files  func(s *store, p *pipeline, dir string, stop <-chan struct{})  // after slowFiles, without pipeMu; dir = pipeline_dir
	Status func(u *ui, gtx layout.Context, p pipeline) []layout.FlexChild // rows appended to the Status box
	Box    string                                                         // title of a third box; "" = none
	Draw   func(u *ui, gtx layout.Context, p pipeline) layout.Dimensions  // that box's content
	Feed   func(s *store, t float64, sums map[string][2]float64)          // each collector packet, s.mu held; sums: group -> {up, down} bits/s
}

var addon pipeAddon
