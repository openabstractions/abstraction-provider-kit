package engineproc

import (
	"fmt"
	"net"
	"os"
	"time"
)

// networkChild is the fake engine of the network deny tests (KIT-P7). It
// connects to the provider's loopback listener (OA_KIT_DIAL) and opens a TCP
// listener on 127.0.0.1, writing what each call answered, then serves one
// connection on the AF_UNIX path OA_KIT_UNIX and exits. A TCP listener the
// kernel let it open stays open until that connection, so the provider can
// try to reach it first.
func networkChild() {
	c, err := net.DialTimeout("tcp", os.Getenv("OA_KIT_DIAL"), 5*time.Second)
	if err == nil {
		c.Close()
		fmt.Println("dial=allowed")
	} else {
		fmt.Println("dial=refused: " + err.Error())
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err == nil {
		fmt.Println("listen=opened " + l.Addr().String())
	} else {
		fmt.Println("listen=refused: " + err.Error())
	}
	u, err := net.Listen("unix", os.Getenv("OA_KIT_UNIX"))
	if err != nil {
		fmt.Println("unix=refused: " + err.Error())
		os.Exit(3)
	}
	fmt.Println("unix=allowed")
	conn, err := u.Accept()
	if err != nil {
		os.Exit(4)
	}
	conn.Write([]byte("served over AF_UNIX\n"))
	conn.Close()
	u.Close()
	if l != nil {
		l.Close()
	}
	os.Exit(0)
}
