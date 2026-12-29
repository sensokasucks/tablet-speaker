// TabletSpeaker (PC side): sends whatever the PC is playing to the Tablet Speaker
// app. Uses the USB cable (through adb) when it can, otherwise Wi-Fi.
package main

import (
	"context"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
)

const (
	port         = 48123
	framesPerPkt = 300 // 1200 bytes of audio: fits one network packet
	headerLen    = 14
)

var magic = []byte{'T', 'S', 'P', '1'}

// A link is one connection to the tablet.
type link interface {
	send(pkt []byte) error
	alive() bool
	close()
	describe() string
}

// ---------- Wi-Fi (UDP) ----------

type udpLink struct {
	conn     *net.UDPConn
	addr     *net.UDPAddr
	name     string
	lastPong atomic.Int64
}

func (l *udpLink) send(pkt []byte) error {
	_, err := l.conn.WriteToUDP(pkt, l.addr)
	return err
}
func (l *udpLink) alive() bool {
	return time.Since(time.Unix(0, l.lastPong.Load())) < 5*time.Second
}
func (l *udpLink) close()           { l.conn.Close() }
func (l *udpLink) describe() string { return fmt.Sprintf("%s over Wi-Fi (%s)", l.name, l.addr.IP) }

func (l *udpLink) readPongs() {
	buf := make([]byte, 512)
	for {
		n, _, err := l.conn.ReadFromUDP(buf)
		if err != nil {
			return
		}
		if isHello(buf[:n]) {
			l.lastPong.Store(time.Now().UnixNano())
		}
	}
}

func isHello(b []byte) bool {
	return len(b) >= 5 && string(b[:4]) == string(magic) && b[4] == 1
}

// findOverWifi shouts on every network the PC is on and returns the first tablet that answers.
func findOverWifi(explicit string) *udpLink {
	type target struct{ local, remote net.IP }
	var targets []target
	if explicit != "" {
		if ip := net.ParseIP(explicit); ip != nil {
			targets = append(targets, target{nil, ip})
		}
	}
	ifaces, _ := net.Interfaces()
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip4 := ipn.IP.To4()
			mask := ipn.Mask
			if len(mask) == 16 {
				mask = mask[12:]
			}
			if ip4 == nil || len(mask) != 4 {
				continue
			}
			ipn = &net.IPNet{IP: ip4, Mask: mask}
			bcast := make(net.IP, 4)
			for i := range bcast {
				bcast[i] = ip4[i] | ^ipn.Mask[i]
			}
			targets = append(targets, target{ip4, bcast})
		}
	}
	found := make(chan *udpLink, len(targets))
	var wg sync.WaitGroup
	for _, t := range targets {
		wg.Add(1)
		go func(t target) {
			defer wg.Done()
			conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: t.local})
			if err != nil {
				return
			}
			discover := append(append([]byte{}, magic...), 0)
			conn.WriteToUDP(discover, &net.UDPAddr{IP: t.remote, Port: port})
			conn.SetReadDeadline(time.Now().Add(900 * time.Millisecond))
			buf := make([]byte, 512)
			for {
				n, from, err := conn.ReadFromUDP(buf)
				if err != nil {
					conn.Close()
					return
				}
				if isHello(buf[:n]) {
					conn.SetReadDeadline(time.Time{})
					l := &udpLink{conn: conn, addr: &net.UDPAddr{IP: from.IP, Port: port}, name: string(buf[5:n])}
					l.lastPong.Store(time.Now().UnixNano())
					found <- l
					return
				}
			}
		}(t)
	}
	wg.Wait()
	close(found)
	var best *udpLink
	for l := range found {
		if best == nil {
			best = l
		} else {
			l.close()
		}
	}
	if best != nil {
		go best.readPongs()
	}
	return best
}

// ---------- USB (TCP through "adb forward") ----------

type tcpLink struct {
	conn net.Conn
	name string
	mu   sync.Mutex
	dead atomic.Bool
}

func (l *tcpLink) send(pkt []byte) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	frame := make([]byte, 2+len(pkt))
	binary.BigEndian.PutUint16(frame, uint16(len(pkt)))
	copy(frame[2:], pkt)
	l.conn.SetWriteDeadline(time.Now().Add(700 * time.Millisecond))
	_, err := l.conn.Write(frame)
	if err != nil {
		l.dead.Store(true)
	}
	return err
}
func (l *tcpLink) alive() bool      { return !l.dead.Load() }
func (l *tcpLink) close()           { l.conn.Close() }
func (l *tcpLink) describe() string { return l.name + " over USB" }

// watch notices when the tablet or the cable goes away.
func (l *tcpLink) watch() {
	buf := make([]byte, 64)
	for {
		if _, err := l.conn.Read(buf); err != nil {
			l.dead.Store(true)
			return
		}
	}
}

func findADB(explicit string) string {
	if explicit != "" {
		return explicit
	}
	if p, err := exec.LookPath("adb"); err == nil {
		return p
	}
	var guesses []string
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		guesses = append(guesses, filepath.Join(dir, "adb.exe"), filepath.Join(dir, "platform-tools", "adb.exe"))
	}
	if d := os.Getenv("LOCALAPPDATA"); d != "" {
		guesses = append(guesses, filepath.Join(d, "Android", "Sdk", "platform-tools", "adb.exe"))
	}
	for _, v := range []string{"ANDROID_HOME", "ANDROID_SDK_ROOT"} {
		if d := os.Getenv(v); d != "" {
			guesses = append(guesses, filepath.Join(d, "platform-tools", "adb.exe"))
		}
	}
	guesses = append(guesses, `C:\platform-tools\adb.exe`, `C:\adb\adb.exe`)
	for _, g := range guesses {
		if _, err := os.Stat(g); err == nil {
			return g
		}
	}
	return ""
}

// dialForwarded connects to a local port that leads to the tablet and waits for its hello.
func dialForwarded(addr string) *tcpLink {
	conn, err := net.DialTimeout("tcp4", addr, time.Second)
	if err != nil {
		return nil
	}
	conn.SetReadDeadline(time.Now().Add(1500 * time.Millisecond))
	var lenBuf [2]byte
	if _, err := io.ReadFull(conn, lenBuf[:]); err != nil {
		conn.Close()
		return nil
	}
	hello := make([]byte, binary.BigEndian.Uint16(lenBuf[:]))
	if _, err := io.ReadFull(conn, hello); err != nil || !isHello(hello) {
		conn.Close()
		return nil
	}
	conn.SetReadDeadline(time.Time{})
	if tc, ok := conn.(*net.TCPConn); ok {
		tc.SetNoDelay(true)
	}
	l := &tcpLink{conn: conn, name: string(hello[5:])}
	go l.watch()
	return l
}

func findOverUSB(adb string) *tcpLink {
	if adb == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	fwd := fmt.Sprintf("tcp:%d", port)
	if err := exec.CommandContext(ctx, adb, "forward", fwd, fwd).Run(); err != nil {
		return nil // no tablet plugged in, or USB debugging not allowed yet
	}
	return dialForwarded(fmt.Sprintf("127.0.0.1:%d", port))
}

// ---------- streaming ----------

var current atomic.Pointer[link]

func setLink(l link) {
	if l == nil {
		current.Store(nil)
		return
	}
	current.Store(&l)
}

func getLink() link {
	if p := current.Load(); p != nil {
		return *p
	}
	return nil
}

// packer turns captured audio into packets. Only the capture thread touches it.
type packer struct {
	seq  uint32
	pkt  []byte
	fill int
}

func (p *packer) push(samples []int16, rate int) {
	if p.pkt == nil {
		p.pkt = make([]byte, headerLen+framesPerPkt*4)
		copy(p.pkt, magic)
		p.pkt[4] = 2
		p.pkt[13] = 2
		p.fill = headerLen
	}
	for _, s := range samples {
		p.pkt[p.fill] = byte(s)
		p.pkt[p.fill+1] = byte(uint16(s) >> 8)
		p.fill += 2
		if p.fill == len(p.pkt) {
			binary.BigEndian.PutUint32(p.pkt[5:], p.seq)
			binary.BigEndian.PutUint32(p.pkt[9:], uint32(rate))
			p.seq++
			p.fill = headerLen
			if l := getLink(); l != nil {
				l.send(p.pkt)
			}
		}
	}
}

func connectLoop(ip, adb string, useUSB, useWifi bool) {
	ping := append(append([]byte{}, magic...), 3)
	told := false
	var lastUSBTry time.Time
	for {
		l := getLink()
		if l != nil {
			if l.alive() {
				l.send(ping)
				time.Sleep(time.Second)
				continue
			}
			fmt.Println("Lost the tablet. Looking for it again...")
			setLink(nil)
			l.close()
			told = true
		}
		var found link
		if useUSB && time.Since(lastUSBTry) > 3*time.Second {
			lastUSBTry = time.Now()
			if t := findOverUSB(adb); t != nil {
				found = t
			}
		}
		if found == nil && useWifi {
			if u := findOverWifi(ip); u != nil {
				found = u
			}
		}
		if found != nil {
			setLink(found)
			fmt.Println("Connected to " + found.describe() + ". Sound from this PC now plays on the tablet.")
			told = false
			continue
		}
		if !told {
			fmt.Println("Looking for the tablet... open the Tablet Speaker app on it.")
			told = true
		}
		time.Sleep(time.Second)
	}
}

func main() {
	ip := flag.String("ip", "", "tablet's Wi-Fi address, if it is not found automatically")
	adbPath := flag.String("adb", "", "path to adb.exe (for USB)")
	onlyUSB := flag.Bool("usb", false, "use the USB cable only")
	onlyWifi := flag.Bool("wifi", false, "use Wi-Fi only")
	test := flag.String("test", "", "(testing) connect to this local address as if it were the USB cable")
	flag.Parse()

	fmt.Println("Tablet Speaker - PC side. Leave this window open; close it to stop.")
	adb := ""
	if !*onlyWifi {
		adb = findADB(*adbPath)
		if adb == "" {
			fmt.Println("USB: adb.exe not found, so only Wi-Fi will be used. (See the README to enable USB.)")
			if *onlyUSB {
				os.Exit(1)
			}
		}
	}
	if *test != "" {
		l := dialForwarded(*test)
		if l == nil {
			fmt.Println("test: nothing answered at " + *test)
			os.Exit(1)
		}
		setLink(l)
	}
	go connectLoop(*ip, adb, !*onlyWifi, !*onlyUSB)

	runtime.LockOSThread()
	p := &packer{}
	for {
		err := capture(p.push)
		if err != nil && !errors.Is(err, errDeviceChanged) {
			fmt.Println("Audio capture stopped:", err, "- retrying.")
			time.Sleep(2 * time.Second)
		}
	}
}

var errDeviceChanged = errors.New("output device changed")
