package main

import (
	"log"
	"runtime/debug"
)

// safely corre una vuelta de un worker de fondo y convierte un panic en un log. Sin esto, un panic en un
// scheduler (push, recordatorios, purga, denuncias, crews temporales) tiraba todo el proceso de la API: net/http
// solo recupera los panics dentro de los handlers. El worker sigue con la próxima vuelta.
func safely(name string, fn func()) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("%s: panic recovered: %v\n%s", name, r, debug.Stack())
		}
	}()
	fn()
}
