// Default xtemplate CLI: core plugins, watchfs, git; default controller is watchfs.
package main

import (
	"github.com/infogulch/xtemplate"
	"github.com/infogulch/xtemplate/app"

	_ "github.com/infogulch/xtemplate/plugins/dotauthz"
	_ "github.com/infogulch/xtemplate/plugins/dotbus"
	_ "github.com/infogulch/xtemplate/plugins/dotflags"
	_ "github.com/infogulch/xtemplate/plugins/dotfs"
	_ "github.com/infogulch/xtemplate/plugins/dotnats"
	_ "github.com/infogulch/xtemplate/plugins/dotsmtp"
	_ "github.com/infogulch/xtemplate/plugins/dotsql"

	_ "github.com/infogulch/xtemplate/controllers/git"
	_ "github.com/infogulch/xtemplate/controllers/watchfs"

	_ "github.com/ncruces/go-sqlite3/driver"
)

func main() {
	xtemplate.DefaultControllerType = "watchfs"
	app.Main()
}
