// h5-proxy 是一个极简的路径分流反向代理，用于公网 H5 联调：
//
//	/api/*  -> 网关管理端 API (默认 127.0.0.1:8081)
//	其余     -> HBuilderX 的 H5 dev server (默认 127.0.0.1:5176)
//
// 背景：手机通过公网域名打开 H5 时，页面里的 127.0.0.1 指向手机自己，
// 无法访问运行在 Mac 上的网关。让前端改用同源相对路径 /api/...，
// 再由本代理转发到网关，即可解决授权请求发不出去的问题。
package main

import (
	"flag"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
)

func main() {
	listen := flag.String("addr", "127.0.0.1:5180", "listen address")
	api := flag.String("api", "http://127.0.0.1:8081", "API upstream")
	web := flag.String("web", "http://127.0.0.1:5176", "H5 dev server upstream")
	flag.Parse()

	apiURL, err := url.Parse(*api)
	if err != nil {
		log.Fatalf("bad -api: %v", err)
	}
	webURL, err := url.Parse(*web)
	if err != nil {
		log.Fatalf("bad -web: %v", err)
	}

	apiProxy := httputil.NewSingleHostReverseProxy(apiURL)
	webProxy := httputil.NewSingleHostReverseProxy(webURL)

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			apiProxy.ServeHTTP(w, r)
			return
		}
		webProxy.ServeHTTP(w, r)
	})

	log.Printf("h5-proxy listening addr=%s api=%s web=%s", *listen, *api, *web)
	if err := http.ListenAndServe(*listen, handler); err != nil {
		log.Fatalf("h5-proxy: %v", err)
	}
}
