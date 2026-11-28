package postgres

import "github.com/google/uuid"

// uuidArg prepara un id para compararlo con una columna UUID como `col = $n::uuid`, que usa el índice de la
// columna. La forma vieja, `col::text = $n`, convierte cada fila a texto y obliga a recorrer la tabla entera.
//
// Un id que no es un UUID válido pasa como NULL: no coincide con ninguna fila, igual que con la comparación
// como texto, y no hace fallar la consulta (`'abc'::uuid` daría error). No usarlo en un parámetro que la misma
// consulta también compara como texto (por ejemplo `LOWER(slug) = LOWER($n)` o notBlockedSQL).
func uuidArg(id string) interface{} {
	parsed, err := uuid.Parse(id)
	if err != nil {
		return nil
	}
	return parsed.String()
}
