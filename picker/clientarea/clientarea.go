// Package clientarea is the one definition of how a tmux client's content
// width is derived from client_width and the session's side-status column.
package clientarea

// SidebarWidthFormat expands to the side-status columns tmux actually draws
// for the client's session: 0 when side-status is off (or the tmux predates
// the option) and 0 when client_width <= side-status-width, since tmux then
// drops the sidebar (CLIENT_SIDESTATUSOFF) and the window keeps the full
// client width.
const SidebarWidthFormat = "#{?#{&&:#{||:#{==:#{side-status},left},#{==:#{side-status},right}},#{e|>:#{client_width},#{side-status-width}}},#{side-status-width},0}"

// ContentWidth is cw minus the sidebar columns. A sidebar that is not
// positive or does not fit inside cw is not drawn, so it is ignored.
func ContentWidth(cw, sidebar int) int {
	if 0 < sidebar && sidebar < cw {
		return cw - sidebar
	}
	return cw
}
