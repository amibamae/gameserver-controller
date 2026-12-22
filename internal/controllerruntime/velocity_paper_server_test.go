package controllerruntime_test

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	paperDigest     = "5ee4f542f628a14c644410b08c94ea42e772ef4d29fe92973636b6813d4eaffc"
	mojangDigest    = "1066970b09e9c671844572291c4a871cc1ac2b85838bf7004fa0e778e10f1358"
	paperProperties = `server-ip=127.0.0.1
server-port=%d
online-mode=false
enforce-secure-profile=false
enable-query=false
enable-rcon=false
allow-nether=true
level-name=world
level-type=minecraft:flat
generate-structures=false
spawn-protection=0
difficulty=peaceful
view-distance=2
simulation-distance=2
`
)

type paperServer struct {
	dir, addr string
	input     io.WriteCloser
	done      chan struct{}
	stop      func()
}

// Pin both the launcher and its vanilla input. Nothing is fetched by the
// test. Each server has an empty working directory and no inherited secrets.
func stagePaperJar(t *testing.T, dir, env, name, digest string) {
	t.Helper()
	source := os.Getenv(env)
	if !filepath.IsAbs(source) {
		t.Fatalf("missing absolute path in %s", env)
	}
	data, err := os.ReadFile(source)
	if err != nil || fmt.Sprintf("%x", sha256.Sum256(data)) != digest {
		t.Fatalf("wrong artifact for %s", env)
	}
	putPaperFile(t, dir, name, data)
}

func putPaperFile(t *testing.T, dir, name string, data []byte) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func launchPaper(t *testing.T, world []byte) *paperServer {
	t.Helper()
	return startPaper(t, world, paperProperties)
}

// The seed and independent readback accept only a direct loopback test
// client for each test player. Leave the real proxy-to-Paper compression negotiation unchanged.
func directPaper(t *testing.T, world []byte) *paperServer {
	t.Helper()
	s := startPaper(t, world, paperProperties+"network-compression-threshold=-1\n")
	for _, player := range paperPlayers {
		joinPaperProxy(t, s.addr, player.name, "localhost")
		s.expect(t, player.name+" joined the game", 8*time.Second)
	}
	return s
}

func startPaper(t *testing.T, world []byte, properties string) *paperServer {
	t.Helper()
	if os.Getenv("GSC_PAPER_EULA") != "accepted" {
		t.Fatal("explicit Minecraft EULA acknowledgement required")
	}
	dir := t.TempDir()
	stagePaperJar(t, dir, "GSC_PAPER_JAR", "paper.jar", paperDigest)
	stagePaperJar(t, dir, "GSC_MOJANG_JAR", "cache/mojang_1.21.4.jar", mojangDigest)
	putPaperFile(t, dir, "eula.txt", []byte("eula=true\n"))
	putPaperFile(t, dir, "bukkit.yml", []byte("settings:\n  allow-end: true\n  connection-throttle: -1\n"))
	if world != nil {
		stagePaperWorld(t, dir, world)
	}
	socket := localSocket(t)
	addr := socket.Addr().(*net.TCPAddr)
	putPaperFile(t, dir, "server.properties", []byte(fmt.Sprintf(properties, addr.Port)))
	socket.Close()
	s := &paperServer{dir: dir, addr: addr.String(), done: make(chan struct{})}
	s.start(t)
	s.expect(t, "For help, type", 60*time.Second)
	return s
}

func (s *paperServer) start(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, "java", "-Xms256m", "-Xmx1200m", "-XX:ActiveProcessorCount=2", "-XX:TieredStopAtLevel=1", "-Dterminal.jline=false", "-Dterminal.ansi=false", "-Duser.language=en", "-Duser.country=US", "-jar", "paper.jar", "--nogui")
	cmd.Dir = s.dir
	cmd.Env = []string{"HOME=" + s.dir}
	out, err := os.Create(filepath.Join(s.dir, "console.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	cmd.Stdout, cmd.Stderr = out, out
	if s.input, err = cmd.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var result error
	go func() { result = cmd.Wait(); close(s.done) }()
	s.stop = sync.OnceFunc(func() {
		_, _ = io.WriteString(s.input, "stop\n")
		select {
		case <-s.done:
		case <-time.After(15 * time.Second):
			cancel()
			<-s.done
		}
		if result != nil {
			t.Errorf("Paper exited: %v", result)
		}
	})
	t.Cleanup(s.stop)
}

func (s *paperServer) command(t *testing.T, command string) {
	t.Helper()
	if _, err := fmt.Fprintln(s.input, command); err != nil {
		t.Fatal(err)
	}
}

func (s *paperServer) expect(t *testing.T, marker string, timeout time.Duration) {
	t.Helper()
	s.expectCount(t, marker, 1, timeout)
}

func (s *paperServer) expectCount(t *testing.T, marker string, count int, timeout time.Duration) {
	t.Helper()
	deadline := time.After(timeout)
	for {
		data, err := os.ReadFile(filepath.Join(s.dir, "console.log"))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Count(string(data), marker) >= count {
			return
		}
		tail := string(data[max(0, len(data)-1200):])
		select {
		case <-s.done:
			t.Fatalf("Paper stopped before %q: %s", marker, tail)
		case <-deadline:
			t.Fatalf("Paper did not report %q %d time(s): %s", marker, count, tail)
		case <-time.After(100 * time.Millisecond):
		}
	}
}
