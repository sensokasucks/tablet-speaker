//go:build windows

package main

import (
	"fmt"
	"math"
	"syscall"
	"time"
	"unsafe"
)

// WASAPI loopback capture: records what the default output device is playing.
// Talks to COM directly so the program has no outside dependencies.

type guid struct {
	d1 uint32
	d2 uint16
	d3 uint16
	d4 [8]byte
}

var (
	clsidMMDeviceEnumerator = guid{0xBCDE0395, 0xE52F, 0x467C, [8]byte{0x8E, 0x3D, 0xC4, 0x57, 0x92, 0x91, 0x69, 0x2E}}
	iidIMMDeviceEnumerator  = guid{0xA95664D2, 0x9614, 0x4F35, [8]byte{0xA7, 0x46, 0xDE, 0x8D, 0xB6, 0x36, 0x17, 0xE6}}
	iidIAudioClient         = guid{0x1CB9AD4C, 0xDBFA, 0x4C32, [8]byte{0xB1, 0x78, 0xC2, 0xF5, 0x68, 0xA7, 0x03, 0xB2}}
	iidIAudioCaptureClient  = guid{0xC8ADBD64, 0xE71E, 0x48A0, [8]byte{0xA4, 0xDE, 0x18, 0x5C, 0x39, 0x5C, 0xD3, 0x17}}

	ole32              = syscall.NewLazyDLL("ole32.dll")
	procCoInitializeEx = ole32.NewProc("CoInitializeEx")
	procCoCreate       = ole32.NewProc("CoCreateInstance")
	procCoTaskMemFree  = ole32.NewProc("CoTaskMemFree")
	winmm              = syscall.NewLazyDLL("winmm.dll")
	procTimeBegin      = winmm.NewProc("timeBeginPeriod")
)

// Method positions in each COM interface (0-2 are IUnknown).
const (
	release                 = 2
	enumGetDefaultEndpoint  = 4
	deviceActivate          = 3
	deviceGetID             = 5
	clientInitialize        = 3
	clientGetMixFormat      = 8
	clientStart             = 10
	clientStop              = 11
	clientGetService        = 14
	captureGetBuffer        = 3
	captureReleaseBuffer    = 4
	captureGetNextPacketLen = 5

	clsctxAll       = 23
	streamLoopback  = 0x00020000
	bufferSilent    = 0x2
	formatPCM       = 1
	formatFloat     = 3
	formatExtension = 0xFFFE
)

type waveFormat struct {
	tag        uint16
	channels   uint16
	rate       uint32
	avgBytes   uint32
	blockAlign uint16
	bits       uint16
	cbSize     uint16
}

// Values Windows writes into. They are package variables so their addresses never move.
var out struct {
	enumerator, device, probe, client, capture uintptr
	format                                     uintptr
	id                                         uintptr
	data                                       uintptr
	frames, flags, next                        uint32
	devPos, qpcPos                             uint64
}

func method(obj uintptr, index uintptr) uintptr {
	vtbl := *(*uintptr)(unsafe.Pointer(obj))
	return *(*uintptr)(unsafe.Pointer(vtbl + index*unsafe.Sizeof(uintptr(0))))
}

func hr(r uintptr, what string) error {
	if int32(uint32(r)) < 0 {
		return fmt.Errorf("%s failed (0x%08X)", what, uint32(r))
	}
	return nil
}

func drop(obj *uintptr) {
	if *obj != 0 {
		syscall.SyscallN(method(*obj, release), *obj)
		*obj = 0
	}
}

func utf16At(p uintptr) string {
	if p == 0 {
		return ""
	}
	var s []uint16
	for i := uintptr(0); ; i += 2 {
		c := *(*uint16)(unsafe.Pointer(p + i))
		if c == 0 {
			break
		}
		s = append(s, c)
	}
	return syscall.UTF16ToString(s)
}

// defaultDeviceID returns the ID of the current default output, leaving the device in *slot.
func defaultDeviceID(slot *uintptr) (string, error) {
	drop(slot)
	r, _, _ := syscall.SyscallN(method(out.enumerator, enumGetDefaultEndpoint), out.enumerator,
		0 /* eRender */, 0 /* eConsole */, uintptr(unsafe.Pointer(slot)))
	if err := hr(r, "finding the default output device"); err != nil {
		return "", err
	}
	out.id = 0
	r, _, _ = syscall.SyscallN(method(*slot, deviceGetID), *slot, uintptr(unsafe.Pointer(&out.id)))
	if err := hr(r, "reading the device id"); err != nil {
		return "", err
	}
	id := utf16At(out.id)
	procCoTaskMemFree.Call(out.id)
	return id, nil
}

var comReady bool

// capture records the PC's sound and hands it to emit as 16-bit stereo until something goes wrong.
func capture(emit func(samples []int16, rate int)) error {
	if !comReady {
		procCoInitializeEx.Call(0, 0 /* multithreaded */)
		procTimeBegin.Call(1)
		comReady = true
	}
	defer func() {
		if out.client != 0 {
			syscall.SyscallN(method(out.client, clientStop), out.client)
		}
		drop(&out.capture)
		drop(&out.client)
		drop(&out.probe)
		drop(&out.device)
		drop(&out.enumerator)
		if out.format != 0 {
			procCoTaskMemFree.Call(out.format)
			out.format = 0
		}
	}()

	r, _, _ := procCoCreate.Call(uintptr(unsafe.Pointer(&clsidMMDeviceEnumerator)), 0, clsctxAll,
		uintptr(unsafe.Pointer(&iidIMMDeviceEnumerator)), uintptr(unsafe.Pointer(&out.enumerator)))
	if err := hr(r, "starting Windows audio"); err != nil {
		return err
	}
	deviceID, err := defaultDeviceID(&out.device)
	if err != nil {
		return err
	}
	r, _, _ = syscall.SyscallN(method(out.device, deviceActivate), out.device,
		uintptr(unsafe.Pointer(&iidIAudioClient)), clsctxAll, 0, uintptr(unsafe.Pointer(&out.client)))
	if err := hr(r, "opening the output device"); err != nil {
		return err
	}
	r, _, _ = syscall.SyscallN(method(out.client, clientGetMixFormat), out.client, uintptr(unsafe.Pointer(&out.format)))
	if err := hr(r, "reading the audio format"); err != nil {
		return err
	}
	wf := (*waveFormat)(unsafe.Pointer(out.format))
	channels, rate := int(wf.channels), int(wf.rate)
	block, bits := int(wf.blockAlign), int(wf.bits)
	isFloat := wf.tag == formatFloat
	if wf.tag == formatExtension && wf.cbSize >= 22 {
		// WAVEFORMATEXTENSIBLE: the real format is the first field of SubFormat, 24 bytes in.
		isFloat = *(*uint32)(unsafe.Pointer(out.format + 24)) == formatFloat
	} else if wf.tag != formatFloat && wf.tag != formatPCM {
		return fmt.Errorf("unsupported audio format tag %d", wf.tag)
	}
	bytesPer := block / channels
	if channels < 1 || (isFloat && bytesPer != 4) || (!isFloat && (bytesPer < 2 || bytesPer > 4)) {
		return fmt.Errorf("unsupported audio format: %d-bit, %d channels", bits, channels)
	}

	const bufferDuration = 2000000 // 200 ms, in 100 ns units
	r, _, _ = syscall.SyscallN(method(out.client, clientInitialize), out.client,
		0 /* shared */, streamLoopback, bufferDuration, 0, out.format, 0)
	if err := hr(r, "starting loopback capture"); err != nil {
		return err
	}
	r, _, _ = syscall.SyscallN(method(out.client, clientGetService), out.client,
		uintptr(unsafe.Pointer(&iidIAudioCaptureClient)), uintptr(unsafe.Pointer(&out.capture)))
	if err := hr(r, "opening the capture stream"); err != nil {
		return err
	}
	r, _, _ = syscall.SyscallN(method(out.client, clientStart), out.client)
	if err := hr(r, "starting the capture stream"); err != nil {
		return err
	}
	fmt.Printf("Capturing PC sound (%d Hz, %d channels).\n", rate, channels)

	sample := func(p unsafe.Pointer) float64 {
		switch {
		case isFloat:
			return float64(*(*float32)(p))
		case bytesPer == 2:
			return float64(*(*int16)(p)) / 32768
		case bytesPer == 3:
			b := (*[3]byte)(p)
			return float64(int32(uint32(b[0])<<8|uint32(b[1])<<16|uint32(b[2])<<24)) / 2147483648
		default:
			return float64(*(*int32)(p)) / 2147483648
		}
	}
	clip := func(v float64) int16 {
		v = math.Round(v * 32767)
		if v > 32767 {
			return 32767
		}
		if v < -32768 {
			return -32768
		}
		return int16(v)
	}

	var pcm []int16
	lastCheck := time.Now()
	for {
		r, _, _ = syscall.SyscallN(method(out.capture, captureGetNextPacketLen), out.capture, uintptr(unsafe.Pointer(&out.next)))
		if err := hr(r, "reading audio"); err != nil {
			return err
		}
		if out.next == 0 {
			if time.Since(lastCheck) > 2*time.Second {
				// Follow the user if they switch Windows to a different output.
				lastCheck = time.Now()
				if id, err := defaultDeviceID(&out.probe); err == nil && id != deviceID {
					fmt.Println("Windows switched to a different output device; following it.")
					return errDeviceChanged
				}
			}
			time.Sleep(3 * time.Millisecond)
			continue
		}
		r, _, _ = syscall.SyscallN(method(out.capture, captureGetBuffer), out.capture,
			uintptr(unsafe.Pointer(&out.data)), uintptr(unsafe.Pointer(&out.frames)), uintptr(unsafe.Pointer(&out.flags)),
			uintptr(unsafe.Pointer(&out.devPos)), uintptr(unsafe.Pointer(&out.qpcPos)))
		if err := hr(r, "reading audio"); err != nil {
			return err
		}
		frames := int(out.frames)
		if cap(pcm) < frames*2 {
			pcm = make([]int16, frames*2)
		}
		pcm = pcm[:frames*2]
		if out.flags&bufferSilent != 0 || out.data == 0 {
			for i := range pcm {
				pcm[i] = 0
			}
		} else {
			for f := 0; f < frames; f++ {
				base := out.data + uintptr(f*block)
				at := func(c int) float64 { return sample(unsafe.Pointer(base + uintptr(c*bytesPer))) }
				var l, rr float64
				switch {
				case channels == 1:
					l = at(0)
					rr = l
				case channels == 2:
					l, rr = at(0), at(1)
				default:
					// Surround: fold centre and rear speakers into left/right.
					l, rr = at(0), at(1)
					c := at(2) * 0.707
					l += c
					rr += c
					if channels >= 6 {
						l += at(4) * 0.5
						rr += at(5) * 0.5
					}
					if channels >= 8 {
						l += at(6) * 0.5
						rr += at(7) * 0.5
					}
				}
				pcm[f*2] = clip(l)
				pcm[f*2+1] = clip(rr)
			}
		}
		r, _, _ = syscall.SyscallN(method(out.capture, captureReleaseBuffer), out.capture, uintptr(out.frames))
		if err := hr(r, "reading audio"); err != nil {
			return err
		}
		emit(pcm, rate)
	}
}
