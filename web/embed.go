// Package web 保存需要内嵌进二进制的静态资源。
// 前端为单文件页面，无构建流程，直接随二进制分发。
package web

import "embed"

// Files 是前端资源的只读文件系统，根目录下只有 index.html。
//
//go:embed index.html
var Files embed.FS
