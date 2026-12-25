//go:build windows

package main

// The neutral Windows layout shared by daybook, constable and the window: the product, component and layout
// names. The same constant block is in daybook/layout_windows.go, constable/layout.go and window/layout_windows.go;
// TestLayoutSameInAllModules (daybook) keeps them equal.
const (
	// Product and component names.
	Product       = `usualsuspects`
	ProductName   = `Usual Suspects`
	HostCollector = `daybook`
	NetCollector  = `constable`
	QueryClient   = `whodunit`

	// Install and data folders, and the stream socket.
	ProgramDir   = `C:\Program Files\` + Product
	DataRoot     = `C:\ProgramData\` + Product
	DaybookDir   = DataRoot + `\` + HostCollector
	SocketPath   = DataRoot + `\` + HostCollector + `-stream\stream.sock`
	ConstableDir = DataRoot + `\` + NetCollector

	// Scheduled tasks.
	TaskFolder    = `\` + Product + `\`
	DaybookTask   = HostCollector
	ConstableTask = NetCollector

	// Executable file names.
	WindowExe        = Product + `.exe`
	HostCollectorExe = HostCollector + `.exe`
	NetCollectorExe  = NetCollector + `.exe`
	QueryClientExe   = QueryClient + `.exe`

	// Window identity, per-user folder and settings file.
	// WindowTitle is the window's title bar text; tools\capture-window.ps1 finds the window by it.
	WindowTitle       = ProductName
	ToastAUMID        = Product + `.window`
	InstanceMutexName = `Local\` + Product + `.window`
	LocalDir          = Product
	SettingsFile      = `settings.json`

	// The network collector's trace session, the alert source and the stream defaults.
	TraceSession      = Product + `-kernel-network`
	AlertSource       = Product
	DefaultStreamUser = HostCollector
	DefaultStreamKey  = HostCollector + `_stream`
)
