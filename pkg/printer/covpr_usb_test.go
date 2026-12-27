package printer

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/i5heu/MentisEterna/internal/config"
)

// covprSwapDiscovery saves and restores the package-level discovery strategy
// variables so each test can stub them without leaking into other tests.
// Tests using this helper must not run in parallel (the seams are globals).
func covprSwapDiscovery(t *testing.T) {
	t.Helper()
	origNewFilePrinter := newFilePrinter
	origFindUSBLP := findUSBLPStrategy
	origFindUSBByID := findUSBByIDStrategy
	t.Cleanup(func() {
		newFilePrinter = origNewFilePrinter
		findUSBLPStrategy = origFindUSBLP
		findUSBByIDStrategy = origFindUSBByID
	})
}

// TestCovprParseUSBID pins the "vid:pid" parser: valid hex pairs (with
// whitespace and case tolerance), and every malformed shape must be rejected
// so a typo in config never sends bytes to the wrong USB device.
func TestCovprParseUSBID(t *testing.T) {
	tests := map[string]struct {
		in      string
		wantVid uint16
		wantPid uint16
		wantOK  bool
	}{
		"valid lower case":     {in: "08a6:003d", wantVid: 0x08A6, wantPid: 0x003D, wantOK: true},
		"valid upper case":     {in: "08A6:003D", wantVid: 0x08A6, wantPid: 0x003D, wantOK: true},
		"whitespace tolerated": {in: " 08a6 : 003d ", wantVid: 0x08A6, wantPid: 0x003D, wantOK: true},
		"max values":           {in: "ffff:ffff", wantVid: 0xFFFF, wantPid: 0xFFFF, wantOK: true},
		"zero values":          {in: "0000:0000", wantVid: 0, wantPid: 0, wantOK: true},
		"missing colon":        {in: "08a6003d", wantOK: false},
		"empty string":         {in: "", wantOK: false},
		"empty vendor":         {in: ":003d", wantOK: false},
		"empty product":        {in: "08a6:", wantOK: false},
		"non-hex vendor":       {in: "zz:003d", wantOK: false},
		"non-hex product":      {in: "08a6:zz", wantOK: false},
		"vendor overflow":      {in: "10000:0001", wantOK: false},
		"product overflow":     {in: "08a6:10000", wantOK: false},
		"extra colon segment":  {in: "08a6:003d:extra", wantOK: false},
		"0x prefix rejected":   {in: "0x08a6:0x003d", wantOK: false},
		"negative rejected":    {in: "-8a6:003d", wantOK: false},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			vid, pid, ok := parseUSBID(tt.in)
			if ok != tt.wantOK {
				t.Fatalf("parseUSBID(%q) ok = %v, want %v", tt.in, ok, tt.wantOK)
			}
			if ok && (vid != tt.wantVid || pid != tt.wantPid) {
				t.Errorf("parseUSBID(%q) = %04x:%04x, want %04x:%04x",
					tt.in, vid, pid, tt.wantVid, tt.wantPid)
			}
		})
	}
}

// TestCovprPrinterUSBID pins the config-facing wrapper: unset, blank, and
// invalid values all report "not ok" so FindPrinter skips the raw-USB strategy.
func TestCovprPrinterUSBID(t *testing.T) {
	tests := map[string]struct {
		configured string
		wantVid    uint16
		wantPid    uint16
		wantOK     bool
	}{
		"unset":        {configured: "", wantOK: false},
		"blank":        {configured: "   ", wantOK: false},
		"invalid":      {configured: "bogus", wantOK: false},
		"valid":        {configured: "08a6:003d", wantVid: 0x08A6, wantPid: 0x003D, wantOK: true},
		"valid padded": {configured: " 04b8:0202\n", wantVid: 0x04B8, wantPid: 0x0202, wantOK: true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			config.Reset()
			t.Cleanup(config.Reset)
			config.Get().Printer.USBID = tt.configured
			vid, pid, ok := PrinterUSBID()
			if ok != tt.wantOK {
				t.Fatalf("PrinterUSBID() ok = %v, want %v", ok, tt.wantOK)
			}
			if ok && (vid != tt.wantVid || pid != tt.wantPid) {
				t.Errorf("PrinterUSBID() = %04x:%04x, want %04x:%04x", vid, pid, tt.wantVid, tt.wantPid)
			}
		})
	}
}

// TestCovprFindPrinterConfiguredDeviceFailsFallsBack verifies strategy
// ordering: when the configured device node cannot be opened, FindPrinter must
// fall through to usblp auto-detect instead of giving up.
func TestCovprFindPrinterConfiguredDeviceFailsFallsBack(t *testing.T) {
	covprSwapDiscovery(t)
	config.Reset()
	t.Cleanup(config.Reset)
	config.Get().Printer.Device = "/dev/nonexistent-lp9"
	config.Get().Printer.USBID = "08a6:003d"

	newFilePrinter = func(devicePath string) (Printer, error) {
		return nil, errors.New("open failed")
	}
	wantPrinter := &mockPrinter{}
	findUSBLPStrategy = func() (Printer, error) {
		return wantPrinter, nil
	}
	findUSBByIDStrategy = func(vendorID, productID uint16) (Printer, error) {
		t.Fatal("raw USB strategy must not run when usblp succeeded")
		return nil, nil
	}

	got, err := FindPrinter()
	if err != nil {
		t.Fatalf("FindPrinter returned error: %v", err)
	}
	if got != wantPrinter {
		t.Errorf("FindPrinter returned %T, want the usblp mock", got)
	}
}

// TestCovprFindPrinterUSBLPWithoutDeviceConfig verifies that with no
// configured device, usblp auto-detect is tried first and wins.
func TestCovprFindPrinterUSBLPWithoutDeviceConfig(t *testing.T) {
	covprSwapDiscovery(t)
	config.Reset()
	t.Cleanup(config.Reset)

	newFilePrinter = func(devicePath string) (Printer, error) {
		t.Fatal("newFilePrinter must not be called without a configured device")
		return nil, nil
	}
	wantPrinter := &mockPrinter{}
	findUSBLPStrategy = func() (Printer, error) {
		return wantPrinter, nil
	}
	findUSBByIDStrategy = func(vendorID, productID uint16) (Printer, error) {
		t.Fatal("raw USB strategy must not run when usblp succeeded")
		return nil, nil
	}

	got, err := FindPrinter()
	if err != nil {
		t.Fatalf("FindPrinter returned error: %v", err)
	}
	if got != wantPrinter {
		t.Errorf("FindPrinter returned %T, want the usblp mock", got)
	}
}

// TestCovprFindPrinterExhaustedWithoutUSBID verifies the final error path when
// no device is configured, usblp finds nothing, and no usb_id is set: the raw
// USB strategy must be skipped entirely.
func TestCovprFindPrinterExhaustedWithoutUSBID(t *testing.T) {
	covprSwapDiscovery(t)
	config.Reset()
	t.Cleanup(config.Reset)

	findUSBLPStrategy = func() (Printer, error) {
		return nil, errors.New("no usblp device")
	}
	findUSBByIDStrategy = func(vendorID, productID uint16) (Printer, error) {
		t.Fatal("raw USB strategy must be skipped when usb_id is unset")
		return nil, nil
	}

	pr, err := FindPrinter()
	if err == nil {
		t.Fatal("FindPrinter should fail when all strategies are exhausted")
	}
	if pr != nil {
		t.Errorf("FindPrinter returned non-nil printer %v on failure", pr)
	}
}

// TestCovprFindPrinterExhaustedWithInvalidUSBID verifies that a malformed
// usb_id config is treated like an unset one (raw USB strategy skipped).
func TestCovprFindPrinterExhaustedWithInvalidUSBID(t *testing.T) {
	covprSwapDiscovery(t)
	config.Reset()
	t.Cleanup(config.Reset)
	config.Get().Printer.USBID = "not-a-usb-id"

	findUSBLPStrategy = func() (Printer, error) {
		return nil, errors.New("no usblp device")
	}
	findUSBByIDStrategy = func(vendorID, productID uint16) (Printer, error) {
		t.Fatal("raw USB strategy must be skipped when usb_id is invalid")
		return nil, nil
	}

	if _, err := FindPrinter(); err == nil {
		t.Fatal("FindPrinter should fail when all strategies are exhausted")
	}
}

// TestCovprFindPrinterRawUSBFails verifies the last-resort failure: configured
// device absent, usblp empty, usb_id valid but no matching device — FindPrinter
// must return an error rather than a nil printer with nil error.
func TestCovprFindPrinterRawUSBFails(t *testing.T) {
	covprSwapDiscovery(t)
	config.Reset()
	t.Cleanup(config.Reset)
	config.Get().Printer.USBID = "08a6:003d"

	findUSBLPStrategy = func() (Printer, error) {
		return nil, errors.New("no usblp device")
	}
	findUSBByIDStrategy = func(vendorID, productID uint16) (Printer, error) {
		if vendorID != 0x08A6 || productID != 0x003D {
			t.Errorf("raw USB strategy got %04x:%04x, want 08a6:003d", vendorID, productID)
		}
		return nil, errors.New("device not found")
	}

	pr, err := FindPrinter()
	if err == nil {
		t.Fatal("FindPrinter should fail when the raw USB device is missing")
	}
	if pr != nil {
		t.Errorf("FindPrinter returned non-nil printer %v on failure", pr)
	}
}

// covprWriteSysfsFile creates a file inside a fake sysfs tree, creating parent
// directories as needed.
func covprWriteSysfsFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestCovprFindBulkOutEndpoint builds a fake sysfs device tree in a temp dir
// and pins the endpoint-scanning contract: only interfaces (names containing
// ":") with an ep_* entry whose direction is "out" and type is "Bulk" qualify,
// and the bEndpointAddress hex value is returned.
func TestCovprFindBulkOutEndpoint(t *testing.T) {
	// buildTree creates one fake device directory per subtest.
	buildTree := func(t *testing.T, files map[string]string) string {
		t.Helper()
		root := t.TempDir()
		for rel, content := range files {
			covprWriteSysfsFile(t, filepath.Join(root, rel), content)
		}
		return root
	}

	tests := map[string]struct {
		files map[string]string
		want  uint8
	}{
		"finds bulk out endpoint": {
			files: map[string]string{
				"idVendor":                       "08a6\n", // no colon: skipped
				"1-1:1.0/ep_01/direction":        "out\n",
				"1-1:1.0/ep_01/type":             "Bulk\n",
				"1-1:1.0/ep_01/bEndpointAddress": "01\n",
				"1-1:1.0/ep_82/direction":        "in\n", // IN endpoint: skipped
				"1-1:1.0/ep_82/type":             "Bulk\n",
				"1-1:1.0/ep_82/bEndpointAddress": "82\n",
				"1-1:1.0/not-an-endpoint":        "x", // no ep_ prefix: skipped
			},
			want: 0x01,
		},
		"interrupt out endpoint skipped": {
			files: map[string]string{
				"1-1:1.0/ep_02/direction":        "out",
				"1-1:1.0/ep_02/type":             "Interrupt",
				"1-1:1.0/ep_02/bEndpointAddress": "02",
			},
			want: 0,
		},
		"in direction skipped": {
			files: map[string]string{
				"1-1:1.0/ep_82/direction":        "in",
				"1-1:1.0/ep_82/type":             "Bulk",
				"1-1:1.0/ep_82/bEndpointAddress": "82",
			},
			want: 0,
		},
		"unparseable address skipped": {
			files: map[string]string{
				"1-1:1.0/ep_01/direction":        "out",
				"1-1:1.0/ep_01/type":             "Bulk",
				"1-1:1.0/ep_01/bEndpointAddress": "zz",
			},
			want: 0,
		},
		"missing direction file skipped": {
			files: map[string]string{
				"1-1:1.0/ep_01/type":             "Bulk",
				"1-1:1.0/ep_01/bEndpointAddress": "01",
			},
			want: 0,
		},
		"address whitespace trimmed": {
			files: map[string]string{
				"1-1:1.0/ep_03/direction":        "out\n",
				"1-1:1.0/ep_03/type":             "Bulk\n",
				"1-1:1.0/ep_03/bEndpointAddress": " 03\n",
			},
			want: 0x03,
		},
		"first endpoint in sorted order wins": {
			// os.ReadDir returns entries sorted by name, so ep_01 is scanned
			// before ep_02 — the scan order must stay deterministic.
			files: map[string]string{
				"1-1:1.0/ep_01/direction":        "out",
				"1-1:1.0/ep_01/type":             "Bulk",
				"1-1:1.0/ep_01/bEndpointAddress": "01",
				"1-1:1.0/ep_02/direction":        "out",
				"1-1:1.0/ep_02/type":             "Bulk",
				"1-1:1.0/ep_02/bEndpointAddress": "02",
			},
			want: 0x01,
		},
		"no interface directories": {
			files: map[string]string{
				"idVendor":  "08a6\n",
				"idProduct": "003d\n",
			},
			want: 0,
		},
		"interface dir without endpoints": {
			files: map[string]string{
				"1-1:1.0/bInterfaceNumber": "00",
			},
			want: 0,
		},
		"interface entry that is not a directory": {
			// A regular file named like an interface (contains ":") makes
			// os.ReadDir fail with ENOTDIR — the scan must skip it gracefully.
			files: map[string]string{
				"1-1:1.0": "not a directory",
			},
			want: 0,
		},
		"bulk out endpoint without address file": {
			// direction and type match, but bEndpointAddress is missing:
			// the endpoint must be skipped, not crash the scan.
			files: map[string]string{
				"1-1:1.0/ep_01/direction": "out",
				"1-1:1.0/ep_01/type":      "Bulk",
			},
			want: 0,
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			root := buildTree(t, tt.files)
			if got := findBulkOutEndpoint(root); got != tt.want {
				t.Errorf("findBulkOutEndpoint() = 0x%02x, want 0x%02x", got, tt.want)
			}
		})
	}

	t.Run("missing device path", func(t *testing.T) {
		// A device that disappeared between scan and endpoint lookup must yield
		// 0 (caller falls back to the default endpoint), not a panic.
		missing := filepath.Join(t.TempDir(), "gone")
		if got := findBulkOutEndpoint(missing); got != 0 {
			t.Errorf("findBulkOutEndpoint(missing) = 0x%02x, want 0", got)
		}
	})
}

// TestCovprFindUSBByIDNotFound verifies that requesting a vendor/product pair
// that cannot exist returns an error and a nil printer. 0xFFFF is not an
// assigned USB vendor ID, so this holds on any machine — whether or not
// /sys/bus/usb/devices is readable (an unreadable sysfs also yields an error).
func TestCovprFindUSBByIDNotFound(t *testing.T) {
	pr, err := FindUSBByID(0xFFFF, 0xFFFE)
	if err == nil {
		t.Fatal("FindUSBByID should fail for a nonexistent vendor:product pair")
	}
	if pr != nil {
		t.Errorf("FindUSBByID returned non-nil printer %v on failure", pr)
	}
}

// TestCovprFindUSBDevicesNoMatch exercises the sysfs scan directly. The outcome
// depends on the host (sysfs may be unreadable inside containers), so the
// assertion is deliberately two-sided: either the scan failed, or it succeeded
// and found no device with the impossible ID.
func TestCovprFindUSBDevicesNoMatch(t *testing.T) {
	devs, err := findUSBDevices(0xFFFF, 0xFFFE)
	if err != nil {
		// Unreadable /sys/bus/usb/devices: the error path is the contract.
		return
	}
	if len(devs) != 0 {
		t.Errorf("findUSBDevices found %d device(s) with impossible ID 0xffff:0xfffe", len(devs))
	}
}

// TestCovprNewUSBDevFSPrinterOpenFailure verifies that a device node which
// cannot be opened (bus/device 999 cannot exist on real hardware) produces an
// error and no printer, so FindPrinter can report failure cleanly.
func TestCovprNewUSBDevFSPrinterOpenFailure(t *testing.T) {
	dev := usbDevice{vendor: 0x08A6, product: 0x003D, bus: 999, dev: 999, epOut: 0x01}
	pr, err := newUSBDevFSPrinter(dev)
	if err == nil {
		t.Fatal("newUSBDevFSPrinter should fail for a nonexistent device node")
	}
	if pr != nil {
		t.Errorf("newUSBDevFSPrinter returned non-nil printer %v on failure", pr)
	}
}

// TestCovprUSBDevFSPrinterWriteEmpty verifies the zero-length write shortcut:
// it must succeed without touching the device file descriptor.
func TestCovprUSBDevFSPrinterWriteEmpty(t *testing.T) {
	// A nil *os.File stands in for "no device": the empty-write path must
	// return before any ioctl is attempted.
	p := &usbDevFSPrinter{epOut: 0x01}
	n, err := p.Write(nil)
	if err != nil {
		t.Fatalf("Write(nil) returned error: %v", err)
	}
	if n != 0 {
		t.Errorf("Write(nil) = %d, want 0", n)
	}
}

// TestCovprUSBDevFSPrinterWriteBadFD verifies the ioctl error path: a bulk
// transfer on an invalid descriptor must surface an error instead of silently
// reporting success (which would make print jobs vanish without a trace).
func TestCovprUSBDevFSPrinterWriteBadFD(t *testing.T) {
	// (*os.File)(nil).Fd() returns an invalid descriptor, so the USBDEVFS_BULK
	// ioctl fails with EBADF — this exercises the error branch without hardware.
	p := &usbDevFSPrinter{epOut: 0x01}
	n, err := p.Write([]byte{0x1B, 0x40})
	if err == nil {
		t.Fatal("Write on an invalid descriptor should return an error")
	}
	if n != 0 {
		t.Errorf("Write returned %d bytes on failure, want 0", n)
	}
}

// TestCovprUSBDevFSPrinterCloseBadFD verifies that Close on an invalid
// descriptor still attempts the file close and reports the failure.
func TestCovprUSBDevFSPrinterCloseBadFD(t *testing.T) {
	p := &usbDevFSPrinter{epOut: 0x01}
	err := p.Close()
	if err == nil {
		t.Fatal("Close on an invalid descriptor should return an error")
	}
	if !errors.Is(err, os.ErrInvalid) {
		t.Errorf("Close error = %v, want os.ErrInvalid", err)
	}
}

// TestCovprUSBDevFSPrinterCloseToleratesReleaseFailure pins the documented
// tolerance: when the release-interface ioctl fails (here: ENOTTY because the
// descriptor is a regular file, not a USB device), Close still closes the file
// and returns nil. A stuck interface release must not leak the descriptor.
func TestCovprUSBDevFSPrinterCloseToleratesReleaseFailure(t *testing.T) {
	f, err := os.Create(filepath.Join(t.TempDir(), "not-a-usb-device"))
	if err != nil {
		t.Fatal(err)
	}
	p := &usbDevFSPrinter{f: f, epOut: 0x01}
	if err := p.Close(); err != nil {
		t.Errorf("Close with failing release ioctl = %v, want nil (file close succeeds)", err)
	}
	// The underlying file must actually be closed now.
	if err := f.Close(); !errors.Is(err, os.ErrClosed) {
		t.Errorf("underlying file close error = %v, want os.ErrClosed (already closed)", err)
	}
}
