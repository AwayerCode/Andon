//go:build darwin

package auto

import (
	"context"
	"fmt"
	"strings"
	"structs"
	"sync"
	"sync/atomic"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

const (
	nsApplicationActivationPolicyAccessory uintptr = 1
	nsVariableStatusItemLength           float64 = -1.0
	nsEventTypeApplicationDefined          uintptr = 15
	nsControlStateValueOff                 uintptr = 0
	nsControlStateValueOn                  uintptr = 1
)

type nsPoint struct {
	_    structs.HostLayout
	X, Y float64
}

type menubarActionBinding struct {
	targetID string
	action   MenubarAction
}

var (
	appkitInitOnce sync.Once
	appkitInitErr  error

	dispatchAsyncF        func(queue uintptr, context uintptr, work uintptr)
	dispatchMainQueueAddr uintptr
	autoreleasePoolPush   func() uintptr
	autoreleasePoolPop    func(pool uintptr)
	dispatchWorkCB        uintptr

	clsNSApplication objc.Class
	clsNSStatusBar   objc.Class
	clsNSMenu        objc.Class
	clsNSMenuItem    objc.Class
	clsNSString      objc.Class
	clsNSEvent       objc.Class
	clsTarget        objc.Class

	selSharedApplication   objc.SEL
	selSetActivationPolicy objc.SEL
	selRun                 objc.SEL
	selStop                objc.SEL
	selPostEventAtStart    objc.SEL
	selOtherEventWithType  objc.SEL
	selSystemStatusBar     objc.SEL
	selStatusItemWithLen   objc.SEL
	selRemoveStatusItem    objc.SEL
	selButton              objc.SEL
	selSetTitle            objc.SEL
	selSetMenu             objc.SEL
	selStringWithUTF8      objc.SEL
	selAlloc               objc.SEL
	selNew                 objc.SEL
	selInitWithTitle       objc.SEL
	selInitMenuItem        objc.SEL
	selSeparatorItem       objc.SEL
	selSetAutoenablesItems objc.SEL
	selSetEnabled          objc.SEL
	selSetState            objc.SEL
	selSetTarget           objc.SEL
	selSetAction           objc.SEL
	selSetTag              objc.SEL
	selTag                 objc.SEL
	selSetSubmenu          objc.SEL
	selSetDelegate         objc.SEL
	selRemoveAllItems      objc.SEL
	selAddItem             objc.SEL
	selRetain              objc.SEL
	selRelease             objc.SEL
	selMenuItemClicked     objc.SEL
	selMenuWillOpen        objc.SEL
	selMenuDidClose        objc.SEL

	dispatchMu     sync.Mutex
	dispatchNextID uintptr
	dispatchTasks  = make(map[uintptr]func())

	activeDriverMu sync.Mutex
	activeDriver   *darwinMenubarDriver
)

func newPlatformMenubarDriver() MenubarDriver {
	return &darwinMenubarDriver{}
}

func initAppKitRuntime() error {
	appkitInitOnce.Do(func() {
		if _, err := purego.Dlopen("/System/Library/Frameworks/AppKit.framework/AppKit", purego.RTLD_GLOBAL|purego.RTLD_LAZY); err != nil {
			appkitInitErr = fmt.Errorf("dlopen AppKit: %w", err)
			return
		}
		libSystem, err := purego.Dlopen("/usr/lib/libSystem.B.dylib", purego.RTLD_GLOBAL|purego.RTLD_LAZY)
		if err != nil {
			appkitInitErr = fmt.Errorf("dlopen libSystem: %w", err)
			return
		}
		libObjc, err := purego.Dlopen("/usr/lib/libobjc.A.dylib", purego.RTLD_GLOBAL|purego.RTLD_LAZY)
		if err != nil {
			appkitInitErr = fmt.Errorf("dlopen libobjc: %w", err)
			return
		}

		dispatchMainQueueAddr, err = purego.Dlsym(libSystem, "_dispatch_main_q")
		if err != nil {
			appkitInitErr = fmt.Errorf("dlsym _dispatch_main_q: %w", err)
			return
		}
		purego.RegisterLibFunc(&dispatchAsyncF, libSystem, "dispatch_async_f")
		purego.RegisterLibFunc(&autoreleasePoolPush, libObjc, "objc_autoreleasePoolPush")
		purego.RegisterLibFunc(&autoreleasePoolPop, libObjc, "objc_autoreleasePoolPop")

		dispatchWorkCB = purego.NewCallback(func(workID uintptr) {
			dispatchMu.Lock()
			fn := dispatchTasks[workID]
			delete(dispatchTasks, workID)
			dispatchMu.Unlock()
			if fn == nil {
				return
			}
			pool := autoreleasePoolPush()
			defer autoreleasePoolPop(pool)
			fn()
		})

		clsNSApplication = objc.GetClass("NSApplication")
		clsNSStatusBar = objc.GetClass("NSStatusBar")
		clsNSMenu = objc.GetClass("NSMenu")
		clsNSMenuItem = objc.GetClass("NSMenuItem")
		clsNSString = objc.GetClass("NSString")
		clsNSEvent = objc.GetClass("NSEvent")

		selSharedApplication = objc.RegisterName("sharedApplication")
		selSetActivationPolicy = objc.RegisterName("setActivationPolicy:")
		selRun = objc.RegisterName("run")
		selStop = objc.RegisterName("stop:")
		selPostEventAtStart = objc.RegisterName("postEvent:atStart:")
		selOtherEventWithType = objc.RegisterName("otherEventWithType:location:modifierFlags:timestamp:windowNumber:context:subtype:data1:data2:")
		selSystemStatusBar = objc.RegisterName("systemStatusBar")
		selStatusItemWithLen = objc.RegisterName("statusItemWithLength:")
		selRemoveStatusItem = objc.RegisterName("removeStatusItem:")
		selButton = objc.RegisterName("button")
		selSetTitle = objc.RegisterName("setTitle:")
		selSetMenu = objc.RegisterName("setMenu:")
		selStringWithUTF8 = objc.RegisterName("stringWithUTF8String:")
		selAlloc = objc.RegisterName("alloc")
		selNew = objc.RegisterName("new")
		selInitWithTitle = objc.RegisterName("initWithTitle:")
		selInitMenuItem = objc.RegisterName("initWithTitle:action:keyEquivalent:")
		selSeparatorItem = objc.RegisterName("separatorItem")
		selSetAutoenablesItems = objc.RegisterName("setAutoenablesItems:")
		selSetEnabled = objc.RegisterName("setEnabled:")
		selSetState = objc.RegisterName("setState:")
		selSetTarget = objc.RegisterName("setTarget:")
		selSetAction = objc.RegisterName("setAction:")
		selSetTag = objc.RegisterName("setTag:")
		selTag = objc.RegisterName("tag")
		selSetSubmenu = objc.RegisterName("setSubmenu:")
		selSetDelegate = objc.RegisterName("setDelegate:")
		selRemoveAllItems = objc.RegisterName("removeAllItems")
		selAddItem = objc.RegisterName("addItem:")
		selRetain = objc.RegisterName("retain")
		selRelease = objc.RegisterName("release")
		selMenuItemClicked = objc.RegisterName("menuItemClicked:")
		selMenuWillOpen = objc.RegisterName("menuWillOpen:")
		selMenuDidClose = objc.RegisterName("menuDidClose:")

		clsTarget, err = objc.RegisterClass(
			"AndonMenubarTarget",
			objc.GetClass("NSObject"),
			nil,
			nil,
			[]objc.MethodDef{
				{
					Cmd: selMenuItemClicked,
					Fn: func(self objc.ID, cmd objc.SEL, sender objc.ID) {
						activeDriverMu.Lock()
						drv := activeDriver
						activeDriverMu.Unlock()
						if drv != nil {
							drv.handleClickOnMain(sender)
						}
					},
				},
				{
					Cmd: selMenuWillOpen,
					Fn: func(self objc.ID, cmd objc.SEL, menu objc.ID) {
						activeDriverMu.Lock()
						drv := activeDriver
						activeDriverMu.Unlock()
						if drv != nil {
							drv.handleMenuWillOpenOnMain()
						}
					},
				},
				{
					Cmd: selMenuDidClose,
					Fn: func(self objc.ID, cmd objc.SEL, menu objc.ID) {
						activeDriverMu.Lock()
						drv := activeDriver
						activeDriverMu.Unlock()
						if drv != nil {
							drv.handleMenuDidCloseOnMain()
						}
					},
				},
			},
		)
		if err != nil {
			appkitInitErr = fmt.Errorf("register objc target: %w", err)
			return
		}
	})
	return appkitInitErr
}

func dispatchOnMain(fn func()) {
	dispatchMu.Lock()
	dispatchNextID++
	id := dispatchNextID
	dispatchTasks[id] = fn
	dispatchMu.Unlock()
	dispatchAsyncF(dispatchMainQueueAddr, id, dispatchWorkCB)
}

func nsString(s string) objc.ID {
	clean := strings.ReplaceAll(s, "\x00", "")
	return objc.ID(clsNSString).Send(selStringWithUTF8, clean)
}

type darwinMenubarDriver struct {
	mu          sync.Mutex
	onClick     func(targetID string, action MenubarAction)
	pendingSpec MenubarMenuSpec
	hasPending  bool
	running     bool
	stopped     atomic.Bool

	// Main-thread-only AppKit handles & bindings
	nsApp           objc.ID
	statusItem      objc.ID
	menu            objc.ID
	targetObj       objc.ID
	actionBindings  []menubarActionBinding
	menuOpen        bool
	hasDeferredSpec bool
	deferredSpec    MenubarMenuSpec
	lastAppliedSpec MenubarMenuSpec
	hasApplied      bool
}

func (d *darwinMenubarDriver) SetOnClick(fn func(targetID string, action MenubarAction)) {
	d.mu.Lock()
	d.onClick = fn
	d.mu.Unlock()
}

func (d *darwinMenubarDriver) Update(spec MenubarMenuSpec) {
	d.mu.Lock()
	d.pendingSpec = spec
	d.hasPending = true
	running := d.running
	d.mu.Unlock()

	if !running || d.stopped.Load() {
		return
	}
	dispatchOnMain(func() {
		if d.stopped.Load() {
			return
		}
		d.mu.Lock()
		latest := d.pendingSpec
		has := d.hasPending
		d.mu.Unlock()
		if has {
			d.applySpecOnMain(latest)
		}
	})
}

// Run initializes NSApplication (Accessory policy, no Dock icon) and runs the AppKit event
// loop on OS Thread 0 until Stop() is called or ctx is cancelled.
func (d *darwinMenubarDriver) Run(ctx context.Context) error {
	if err := initAppKitRuntime(); err != nil {
		return err
	}
	if d.stopped.Load() || (ctx != nil && ctx.Err() != nil) {
		return nil
	}

	activeDriverMu.Lock()
	activeDriver = d
	activeDriverMu.Unlock()
	defer func() {
		activeDriverMu.Lock()
		if activeDriver == d {
			activeDriver = nil
		}
		activeDriverMu.Unlock()
	}()

	pool := autoreleasePoolPush()
	nsApp := objc.ID(clsNSApplication).Send(selSharedApplication)
	nsApp.Send(selSetActivationPolicy, nsApplicationActivationPolicyAccessory)

	statusBar := objc.ID(clsNSStatusBar).Send(selSystemStatusBar)
	statusItem := statusBar.Send(selStatusItemWithLen, nsVariableStatusItemLength)
	if statusItem != 0 {
		statusItem.Send(selRetain)
	}
	targetObj := objc.ID(clsTarget).Send(selNew)

	menu := objc.ID(clsNSMenu).Send(selAlloc).Send(selInitWithTitle, nsString("Andon"))
	menu.Send(selSetAutoenablesItems, false)
	menu.Send(selSetDelegate, targetObj)
	statusItem.Send(selSetMenu, menu)

	d.nsApp = nsApp
	d.statusItem = statusItem
	d.menu = menu
	d.targetObj = targetObj

	d.mu.Lock()
	d.running = true
	initialSpec := d.pendingSpec
	hasInitial := d.hasPending
	d.mu.Unlock()

	if hasInitial {
		d.applySpecOnMain(initialSpec)
	} else {
		d.applySpecOnMain(MenubarMenuSpec{Title: "◎"})
	}
	autoreleasePoolPop(pool)

	if ctx != nil {
		done := make(chan struct{})
		defer close(done)
		go func() {
			select {
			case <-ctx.Done():
				d.Stop()
			case <-done:
			}
		}()
	}

	if !d.stopped.Load() {
		nsApp.Send(selRun)
	}

	cleanupPool := autoreleasePoolPush()
	d.cleanupOnMain()
	autoreleasePoolPop(cleanupPool)
	return nil
}

// Stop tears down the status item and posts an application-defined event to exit [NSApp run].
func (d *darwinMenubarDriver) Stop() {
	if !d.stopped.CompareAndSwap(false, true) {
		return
	}
	d.mu.Lock()
	running := d.running
	d.mu.Unlock()
	if !running {
		return
	}
	dispatchOnMain(func() {
		d.cleanupOnMain()
		if d.nsApp != 0 {
			d.nsApp.Send(selStop, objc.ID(0))
			ev := objc.ID(clsNSEvent).Send(
				selOtherEventWithType,
				nsEventTypeApplicationDefined,
				nsPoint{},
				uintptr(0),
				float64(0),
				uintptr(0),
				objc.ID(0),
				int16(0),
				uintptr(0),
				uintptr(0),
			)
			if ev != 0 {
				d.nsApp.Send(selPostEventAtStart, ev, true)
			}
		}
	})
}

func (d *darwinMenubarDriver) cleanupOnMain() {
	d.mu.Lock()
	d.running = false
	d.mu.Unlock()

	if d.statusItem != 0 {
		statusBar := objc.ID(clsNSStatusBar).Send(selSystemStatusBar)
		statusBar.Send(selRemoveStatusItem, d.statusItem)
		d.statusItem.Send(selRelease)
		d.statusItem = 0
	}
	if d.menu != 0 {
		d.menu.Send(selSetDelegate, objc.ID(0))
		d.menu.Send(selRelease)
		d.menu = 0
	}
	if d.targetObj != 0 {
		d.targetObj.Send(selRelease)
		d.targetObj = 0
	}
}

func (d *darwinMenubarDriver) applySpecOnMain(spec MenubarMenuSpec) {
	if d.statusItem == 0 || d.menu == 0 {
		return
	}
	title := spec.Title
	if title == "" {
		title = "◎"
	}
	if btn := d.statusItem.Send(selButton); btn != 0 {
		btn.Send(selSetTitle, nsString(title))
	}
	if d.menuOpen {
		d.deferredSpec = spec
		d.hasDeferredSpec = true
		return
	}
	if d.hasApplied && menubarMenuSpecEqual(d.lastAppliedSpec, spec) {
		return
	}

	d.menu.Send(selRemoveAllItems)
	d.actionBindings = []menubarActionBinding{{}} // index 0 reserved
	d.populateMenuOnMain(d.menu, spec.Items)
	d.lastAppliedSpec = spec
	d.hasApplied = true
}

func (d *darwinMenubarDriver) populateMenuOnMain(menu objc.ID, items []MenubarMenuItem) {
	for _, it := range items {
		switch it.Kind {
		case MenuItemSeparator:
			sep := objc.ID(clsNSMenuItem).Send(selSeparatorItem)
			menu.Send(selAddItem, sep)

		case MenuItemSubmenu:
			mi := objc.ID(clsNSMenuItem).Send(selAlloc).Send(
				selInitMenuItem,
				nsString(it.Title),
				objc.SEL(0),
				nsString(""),
			)
			mi.Send(selSetEnabled, true)
			sub := objc.ID(clsNSMenu).Send(selAlloc).Send(selInitWithTitle, nsString(it.Title))
			sub.Send(selSetAutoenablesItems, false)
			d.populateMenuOnMain(sub, it.Subitems)
			mi.Send(selSetSubmenu, sub)
			sub.Send(selRelease)
			menu.Send(selAddItem, mi)
			mi.Send(selRelease)

		case MenuItemAction:
			tag := len(d.actionBindings)
			d.actionBindings = append(d.actionBindings, menubarActionBinding{
				targetID: it.TargetID,
				action:   it.Action,
			})
			mi := objc.ID(clsNSMenuItem).Send(selAlloc).Send(
				selInitMenuItem,
				nsString(it.Title),
				selMenuItemClicked,
				nsString(""),
			)
			mi.Send(selSetTarget, d.targetObj)
			mi.Send(selSetTag, uintptr(tag))
			mi.Send(selSetEnabled, it.Enabled)
			if it.Checked {
				mi.Send(selSetState, nsControlStateValueOn)
			} else {
				mi.Send(selSetState, nsControlStateValueOff)
			}
			menu.Send(selAddItem, mi)
			mi.Send(selRelease)

		default: // MenuItemHeader, MenuItemInfo
			mi := objc.ID(clsNSMenuItem).Send(selAlloc).Send(
				selInitMenuItem,
				nsString(it.Title),
				objc.SEL(0),
				nsString(""),
			)
			mi.Send(selSetEnabled, false)
			menu.Send(selAddItem, mi)
			mi.Send(selRelease)
		}
	}
}

func (d *darwinMenubarDriver) handleClickOnMain(sender objc.ID) {
	if sender == 0 {
		return
	}
	tag := int(sender.Send(selTag))
	if tag <= 0 || tag >= len(d.actionBindings) {
		return
	}
	binding := d.actionBindings[tag]

	d.mu.Lock()
	fn := d.onClick
	d.mu.Unlock()
	if fn != nil {
		go fn(binding.targetID, binding.action)
	}
}

func (d *darwinMenubarDriver) handleMenuWillOpenOnMain() {
	d.menuOpen = true
}

func (d *darwinMenubarDriver) handleMenuDidCloseOnMain() {
	d.menuOpen = false
	if d.hasDeferredSpec {
		spec := d.deferredSpec
		d.hasDeferredSpec = false
		d.applySpecOnMain(spec)
	}
}
