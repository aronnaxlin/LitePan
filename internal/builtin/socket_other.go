//go:build !unix

package builtin

import (
	"errors"
	"net"
)

func privateDir(string) error {
	return errors.New("本机 CLI 需要 Unix 文件权限，远程访问请指定 --host")
}
func Listen(string) (net.Listener, error) { return nil, privateDir("") }
