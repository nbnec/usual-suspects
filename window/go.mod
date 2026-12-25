module usualsuspects/window

go 1.27.1

require (
	gioui.org v0.10.3
	gioui.org/x v0.10.3
	github.com/go-text/typesetting v0.3.5
	golang.org/x/image v0.26.0
	golang.org/x/sys v0.39.0
	usualsuspects/ui v0.0.0-00010101000000-000000000000
)

require (
	gioui.org/shader v1.0.9 // indirect
	git.wow.st/gmp/jni v0.0.0-20210610011705-34026c7e22d0 // indirect
	github.com/go-ole/go-ole v1.2.6 // indirect
	github.com/godbus/dbus/v5 v5.2.2 // indirect
	golang.org/x/exp v0.0.0-20250408133849-7e4ce0ab07d0 // indirect
	golang.org/x/exp/shiny v0.0.0-20250408133849-7e4ce0ab07d0 // indirect
	golang.org/x/net v0.48.0 // indirect
	golang.org/x/text v0.32.0 // indirect
)

replace usualsuspects/ui => ../ui

replace gioui.org => ../third_party/gioui.org // Gio v0.10.3 with an opt-in transparent clear (third_party/gioui.org/README.usualsuspects.md)
