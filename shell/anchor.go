package shell

import (
	"math"

	"github.com/kario-os/kario/ui"
)

// Scroll anchoring, as CSS's overflow-anchor and RecyclerView's: a page
// updated keeps the first node that showed where it showed, whatever the
// update put above it or took away there (a chat's earlier messages come
// in above those being read). The text layout keeps it in its rows
// (keepText). On the renderer that is the screen, a body a finger dragged
// is kept in the renderer's logical pixels, which only it knows: the frame
// names the node and where it is to stay (scroll.anchor,
// 23-renderer-protocol.md §4), and the offset the renderer laid that frame
// out at is the dragged one from then on (dragLaid). A page that showed
// its top keeps its top, as a browser's does (what was put above shows),
// unless it asks what shows (ui.Screen.View): that one loads what comes
// above as it is scrolled there.

// anchor is a node of a page by its ID, y below the top of the body as it
// showed (negative: above it).
type anchor struct {
	id string
	y  float64
}

// anchors is what of a page stays in place as it is updated: text, in the
// text layout's rows, until it lays the update out (stale: its geometry
// is of the body before the update); updated: replaced since its last
// frame; drag: of a body a finger dragged, in the renderer's logical
// pixels, until the renderer lays out a frame with it.
type anchors struct {
	text    *anchor
	stale   bool
	updated bool
	drag    *anchor
}

// anchorUpdate, as page v is replaced by s: the first node with an ID the
// text layout showed that s still has stays where it is. One not laid out
// yet is kept while s has its node.
func (v *View) anchorUpdate(s *ui.Screen) {
	k := &v.anchors
	k.updated = true
	if k.text != nil && !hasNode(s, k.text.id) {
		k.text = nil
	}
	if k.text == nil && !k.stale && v.bodyH > 0 && (v.scroll > 0 || s.View) {
		for i := range v.S.Body {
			g, ok := v.geom[i]
			if id := v.S.Body[i].ID; ok && id != "" && g[0]+g[1] > v.scroll && g[0] < v.scroll+v.bodyH && hasNode(s, id) {
				k.text = &anchor{id: id, y: float64(g[0] - v.scroll)}
				break
			}
		}
	}
	k.stale = true
}

// keepText: the text layout has laid the body out (geom); an update's
// anchor stays where it showed.
func (v *View) keepText() {
	k := &v.anchors
	if a := k.text; a != nil {
		if g, ok := v.geom[v.indexOf(a.id)]; ok {
			v.scroll = g[0] - int(a.y)
		}
		k.text = nil
	}
	k.stale = false
}

func hasNode(s *ui.Screen, id string) bool {
	for i := range s.Body {
		if s.Body[i].ID == id {
			return true
		}
	}
	return false
}

// dragShown is what of page v, dragged, showed as the renderer last laid
// out its frame (the one before an update): each node of its own with an
// ID, in order, and where it showed. None where that layout is not of the
// frame, or v showed its top and does not ask what shows.
func (c *Core) dragShown(v *View) []anchor {
	l := c.layout
	if !v.dragged || l == nil || l.Screen != v.frameScreen || len(l.Nodes) != v.frameNodes || v.dragOff < 0.5 && !v.S.View {
		return nil
	}
	var shown []anchor
	for i, ids := range v.frameIDs {
		if i >= len(l.Nodes) || l.Nodes[i].Y >= v.dragOff+l.Area {
			break
		}
		if n := l.Nodes[i]; len(ids) == 1 && ids[0] != "" && n.Y+n.H > v.dragOff {
			shown = append(shown, anchor{id: ids[0], y: n.Y - v.dragOff})
		}
	}
	return shown
}

// frameAnchor is the anchor of the frame just made of page v, dragged: the
// one not laid out yet, else the first of shown (dragShown) that is a node
// of its own in the frame; nil for none.
func (c *Core) frameAnchor(v *View, shown []anchor) *FrameAnchor {
	k := &v.anchors
	if k.drag != nil {
		shown = append([]anchor{*k.drag}, shown...)
	}
	k.drag = nil
	for _, a := range shown {
		for i, ids := range v.frameIDs {
			if len(ids) == 1 && ids[0] == a.id && i < len(v.frameBody) && !(v.S.Columns > 1 && isTile(&v.S.Body[v.frameBody[i]])) {
				k.drag = &a
				return &FrameAnchor{Node: i, Y: a.y}
			}
		}
	}
	return nil
}

// dragLaid: the renderer has laid out the frame last sent of the page on
// top, which a finger dragged. The offset it laid the body out at is the
// dragged one (a frame with an anchor moved it by what came above), and
// a drag under way goes on from there.
func (c *Core) dragLaid() {
	v, l := c.current().top(), c.layout
	if v == nil || !v.dragged || l == nil || l.Screen != v.frameScreen || len(l.Nodes) != v.frameNodes {
		return
	}
	if l.numbered() && c.gui != nil && l.Frame != c.gui.frames || !l.numbered() && v.anchors.drag == nil {
		return
	}
	v.anchors.drag = nil
	by := l.Offset - v.dragOff
	for _, s := range []*touchScroll{c.touch.scroll, c.drag.scroll} {
		if s != nil && s.v == v {
			s.l, s.max = l, math.Max(0, l.Content-l.Area)
			if math.Abs(by) >= 0.5 {
				s.from += by
			}
		}
	}
	if math.Abs(by) >= 0.5 {
		v.dragOff = l.Offset
		dragFocus(v, l, l.Offset)
	}
}
