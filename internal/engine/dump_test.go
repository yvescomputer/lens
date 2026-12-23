package engine
import ("testing";"os";"bufio";"encoding/json";"time")
func TestDump(t *testing.T){
 g:=newLogGen(1); f,_:=os.Create("/tmp/lens-eng/logs.ndjson"); w:=bufio.NewWriter(f); e:=json.NewEncoder(w); e.SetEscapeHTML(false)
 for _,x:=range g.events(1000000,time.Date(2026,12,1,0,0,0,0,time.UTC),24*time.Hour){ e.Encode(x)}
 w.Flush();f.Close()
}
