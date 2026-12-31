//go:build windows && (amd64 || 386 || arm64)

package main

import (
	"crypto/sha256"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
	"time"
	"unsafe"

	"codex-downgrade-watch/internal/observer"

	"github.com/jchv/go-webview2/pkg/edge"
	"golang.org/x/sys/windows"
)

// The UI has its own lifetime. In particular it must not keep a terminal
// open, depend on the user's Edge window placement, or own the proxy.
func launchPanel(home string) bool {
	exe, err := os.Executable()
	if err != nil {
		return false
	}
	child := exec.Command(exe, "ui", "--codex-home", home, "--window-host")
	child.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	pipe, err := child.StdoutPipe()
	if err != nil {
		return false
	}
	defer pipe.Close()
	if child.Start() != nil {
		return false
	}
	defer child.Process.Release()
	ready := make(chan bool, 1)
	go func() {
		var banner [6]byte
		_, err := io.ReadFull(pipe, banner[:])
		ready <- err == nil && string(banner[:]) == "ready\n"
	}()
	select {
	case ok := <-ready:
		return ok
	case <-time.After(8 * time.Second):
		return false
	}
}

const (
	panelTitle  = "Codex 降智检测"
	panelStyle  = 0x02CA0000 // WS_CLIPCHILDREN | WS_CAPTION | WS_SYSMENU | WS_MINIMIZEBOX
	panelWidth  = 332
	panelHeight = 224
)

//go:embed panel.png
var panelLogo []byte

//go:embed panel.css
var panelStyles string

type panelPoint struct{ X, Y int32 }
type panelRect struct{ Left, Top, Right, Bottom int32 }
type panelMessage struct {
	Window         uintptr
	Message        uint32
	WParam, LParam uintptr
	Time           uint32
	Point          panelPoint
	Private        uint32
}
type panelClass struct {
	Size, Style                        uint32
	WndProc                            uintptr
	ClassExtra, WindowExtra            int32
	Instance, Icon, Cursor, Background uintptr
	Menu, Name                         *uint16
	SmallIcon                          uintptr
}
type panelMonitor struct {
	Size         uint32
	Bounds, Work panelRect
	Flags        uint32
}

var (
	panelUser       = windows.NewLazySystemDLL("user32.dll")
	panelSetDPI     = panelUser.NewProc("SetThreadDpiAwarenessContext")
	panelDPI        = panelUser.NewProc("GetDpiForWindow")
	panelAdjust     = panelUser.NewProc("AdjustWindowRectExForDpi")
	panelSetPos     = panelUser.NewProc("SetWindowPos")
	panelDefProc    = panelUser.NewProc("DefWindowProcW")
	panelGetMessage = panelUser.NewProc("GetMessageW")
	panelTranslate  = panelUser.NewProc("TranslateMessage")
	panelDispatch   = panelUser.NewProc("DispatchMessageW")
)

func panelIcon(size int32) uintptr {
	h, _, _ := panelUser.NewProc("CreateIconFromResourceEx").Call(uintptr(unsafe.Pointer(&panelLogo[0])), uintptr(len(panelLogo)), 1, 0x00030000, uintptr(size), uintptr(size), 0)
	return h
}

func (r panelRect) width() int32  { return r.Right - r.Left }
func (r panelRect) height() int32 { return r.Bottom - r.Top }

func panelBounds(work panelRect, center panelPoint, dpi int32, frame panelPoint) panelRect {
	w := min(work.width(), (panelWidth*dpi+48)/96+frame.X)
	h := min(work.height(), (panelHeight*dpi+48)/96+frame.Y)
	x := max(work.Left, min(work.Right-w, center.X-w/2))
	y := max(work.Top, min(work.Bottom-h, center.Y-h/2))
	return panelRect{x, y, x + w, y + h}
}

func panelPlacement(hwnd uintptr, dpi int32, suggested *panelRect) {
	mon, _, _ := panelUser.NewProc("MonitorFromWindow").Call(hwnd, 2)
	if suggested != nil {
		mon, _, _ = panelUser.NewProc("MonitorFromRect").Call(uintptr(unsafe.Pointer(suggested)), 2)
	}
	info := panelMonitor{}
	info.Size = uint32(unsafe.Sizeof(info))
	if ok, _, _ := panelUser.NewProc("GetMonitorInfoW").Call(mon, uintptr(unsafe.Pointer(&info))); ok == 0 {
		return
	}
	work := info.Work
	base := work
	if suggested != nil {
		base = *suggested
	}
	center := panelPoint{base.Left + base.width()/2, base.Top + base.height()/2}
	frame := panelRect{}
	if panelAdjust.Find() == nil {
		panelAdjust.Call(uintptr(unsafe.Pointer(&frame)), panelStyle, 0, 0, uintptr(dpi))
	} else {
		panelUser.NewProc("AdjustWindowRectEx").Call(uintptr(unsafe.Pointer(&frame)), panelStyle, 0, 0)
	}
	bounds := panelBounds(work, center, dpi, panelPoint{frame.width(), frame.height()})
	panelSetPos.Call(hwnd, 0, uintptr(bounds.Left), uintptr(bounds.Top), uintptr(bounds.width()), uintptr(bounds.height()), 0x14)
}

func panelAddress(addr string) (string, error) {
	if !observer.IsLoopbackListenAddr(addr) {
		return "", errors.New("the panel needs a local listener")
	}
	host, port, err := net.SplitHostPort(addr)
	n, pErr := strconv.ParseUint(port, 10, 16)
	if err != nil || pErr != nil || n == 0 || (host != "localhost" && !net.ParseIP(host).IsLoopback()) {
		return "", errors.New("invalid local panel address")
	}
	return net.JoinHostPort(host, strconv.FormatUint(n, 10)), nil
}

// Only the dashboard HTML is loaded, from the existing loopback control
// endpoint. An older service can keep handling the current conversation.
func servePanel(addr string) error {
	addr, err := panelAddress(addr)
	if err != nil {
		return err
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if panelSetDPI.Find() == nil {
		previous, _, _ := panelSetDPI.Call(^uintptr(3)) // per-monitor v2
		if previous != 0 {
			defer panelSetDPI.Call(previous)
		}
	}
	name := fmt.Sprintf("CodexDowngradeWatch-%x", sha256.Sum256([]byte(addr)))
	className := windows.StringToUTF16Ptr(name)
	// Serialize the short check-and-create interval on rapid repeat launches.
	gate, err := windows.CreateMutex(nil, false, windows.StringToUTF16Ptr("Local\\"+name))
	if err != nil && !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		return err
	}
	defer windows.CloseHandle(gate)
	wait, err := windows.WaitForSingleObject(gate, 5500)
	if err != nil {
		return err
	}
	if wait != windows.WAIT_OBJECT_0 && wait != windows.WAIT_ABANDONED {
		return errors.New("status window busy")
	}
	locked := true
	defer func() {
		if locked {
			_ = windows.ReleaseMutex(gate)
		}
	}()
	title := windows.StringToUTF16Ptr(panelTitle)
	if found, _, _ := panelUser.NewProc("FindWindowW").Call(uintptr(unsafe.Pointer(className)), uintptr(unsafe.Pointer(title))); found != 0 {
		if iconic, _, _ := panelUser.NewProc("IsIconic").Call(found); iconic != 0 {
			panelUser.NewProc("ShowWindowAsync").Call(found, 9)
		}
		panelUser.NewProc("SetForegroundWindow").Call(found)
		fmt.Fprintln(os.Stdout, "ready")
		return nil
	}
	root, err := os.UserCacheDir()
	if err != nil {
		return err
	}
	data := filepath.Join(root, "CodexDowngradeWatch", "Panel")
	if err := os.MkdirAll(data, 0700); err != nil {
		return err
	}
	view := edge.NewChromium()
	view.DataPath = data
	view.SetGlobalPermission(edge.CoreWebView2PermissionStateDeny)
	proc := func(hwnd, msg, wp, lp uintptr) uintptr {
		switch msg {
		case 0x0002: // WM_DESTROY
			panelUser.NewProc("PostQuitMessage").Call(0)
			return 0
		case 0x0005: // WM_SIZE
			view.Resize()
		case 0x0003: // WM_MOVE
			_ = view.NotifyParentWindowPositionChanged()
		case 0x02e0: // WM_DPICHANGED
			var suggested panelRect
			if lp != 0 {
				panelUser.NewProc("CopyRect").Call(uintptr(unsafe.Pointer(&suggested)), lp)
				panelPlacement(hwnd, int32(wp&0xffff), &suggested)
			}
			view.Resize()
			return 0
		}
		result, _, _ := panelDefProc.Call(hwnd, msg, wp, lp)
		return result
	}
	var instance windows.Handle
	if err := windows.GetModuleHandleEx(2, nil, &instance); err != nil {
		return err
	}
	cursor, _, _ := panelUser.NewProc("LoadCursorW").Call(0, 32512)
	cls := panelClass{Instance: uintptr(instance), Name: className, WndProc: windows.NewCallback(proc), Cursor: cursor, Background: 6, Icon: panelIcon(48), SmallIcon: panelIcon(24)}
	cls.Size = uint32(unsafe.Sizeof(cls))
	if ok, _, err := panelUser.NewProc("RegisterClassExW").Call(uintptr(unsafe.Pointer(&cls))); ok == 0 {
		return err
	}
	// Select the monitor containing the pointer, including monitors with
	// negative coordinates. Measure DPI before showing the frame.
	var cursorPos panelPoint
	panelUser.NewProc("GetCursorPos").Call(uintptr(unsafe.Pointer(&cursorPos)))
	hwnd, _, err := panelUser.NewProc("CreateWindowExW").Call(0, uintptr(unsafe.Pointer(className)), uintptr(unsafe.Pointer(title)), panelStyle, uintptr(cursorPos.X), uintptr(cursorPos.Y), 1, 1, 0, 0, uintptr(instance), 0)
	if hwnd == 0 {
		return err
	}
	dpi := uintptr(96)
	if panelDPI.Find() == nil {
		if n, _, _ := panelDPI.Call(hwnd); n > 0 {
			dpi = n
		}
	}
	panelPlacement(hwnd, int32(dpi), nil)
	if !view.Embed(hwnd) {
		return errors.New("WebView2 not available")
	}
	if s, err := view.GetSettings(); err == nil {
		_ = s.PutIsStatusBarEnabled(false)
		_ = s.PutAreDefaultContextMenusEnabled(false)
		_ = s.PutAreDevToolsEnabled(false)
		_ = s.PutIsZoomControlEnabled(false)
		_ = s.PutAreHostObjectsAllowed(false)
		_ = s.PutIsWebMessageEnabled(false)
	}
	view.Resize()
	target := "http://" + addr + observer.ControlPrefix + "status?window=compact"
	// Keep the native layout with the frame, even if the current Codex
	// session still serves the previous dashboard until its next restart.
	view.Init(`if (location.href === ` + strconv.Quote(target) + ` && window === top) {
        const sheet = new CSSStyleSheet();
        sheet.replaceSync(` + strconv.Quote(panelStyles) + `);
        document.adoptedStyleSheets = [...document.adoptedStyleSheets, sheet];
    }`)
	view.Navigate(target)
	if _, err := fmt.Fprintln(os.Stdout, "ready"); err != nil {
		return err
	}
	panelUser.NewProc("ShowWindow").Call(hwnd, 1)
	panelUser.NewProc("SetForegroundWindow").Call(hwnd)
	_ = view.Show()
	view.Resize()
	view.Focus()
	_ = windows.ReleaseMutex(gate)
	locked = false
	var event panelMessage
	for {
		more, _, _ := panelGetMessage.Call(uintptr(unsafe.Pointer(&event)), 0, 0, 0)
		if int32(more) <= 0 {
			break
		}
		panelTranslate.Call(uintptr(unsafe.Pointer(&event)))
		panelDispatch.Call(uintptr(unsafe.Pointer(&event)))
	}
	runtime.KeepAlive(view)
	return nil
}
