package browser

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/anewverse/anewhand"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/dom"
	"github.com/chromedp/chromedp"
)

type choice struct {
	label, value string
	disabled     bool
}
type selection struct {
	id      cdp.BackendNodeID
	options []choice
}

func readOptions(ctx context.Context, id cdp.BackendNodeID) ([]choice, error) {
	descr, err := chromedp.Call(ctx, dom.DescribeNode, dom.DescribeNodeParams{BackendNodeID: id, Depth: new(int64(4))})
	if err != nil {
		return nil, err
	}
	if descr.Node == nil || descr.Node.LocalName != "select" {
		return nil, anewhand.ErrStale
	}
	var options []choice
	var read func(*cdp.Node, bool)
	read = func(node *cdp.Node, disabled bool) {
		attrs := map[string]string{}
		for i := 0; i+1 < len(node.Attributes); i += 2 {
			attrs[node.Attributes[i]] = node.Attributes[i+1]
		}
		_, inactive := attrs["disabled"]
		disabled = disabled || inactive
		if node.LocalName == "option" {
			var b strings.Builder
			for _, child := range node.Children {
				b.WriteString(child.NodeValue)
			}
			text := strings.Join(strings.Fields(b.String()), " ")
			value, ok := attrs["value"]
			if !ok {
				value = text
			}
			if label := attrs["label"]; label != "" {
				text = label
			}
			options = append(options, choice{text, value, disabled})
			return
		}
		for _, child := range node.Children {
			read(child, disabled)
		}
	}
	read(descr.Node, false)
	if len(options) == 0 || len(options) > 10000 {
		return nil, errors.New("browser: expected a select with 1..10000 options")
	}
	return options, nil
}

func (d *driver) prepareChoice(ctx context.Context, x, y int) error {
	px, py := d.css(x, y)
	hit, err := chromedp.Call(ctx, dom.GetNodeForLocation, dom.GetNodeForLocationParams{X: int64(px), Y: int64(py)})
	if err != nil {
		return err
	}
	node, err := chromedp.Call(ctx, dom.DescribeNode, dom.DescribeNodeParams{BackendNodeID: hit.BackendNodeID})
	if err != nil {
		return err
	}
	if node.Node == nil || node.Node.LocalName != "select" {
		return nil
	}
	choices, err := readOptions(ctx, hit.BackendNodeID)
	if err != nil {
		return err
	}
	d.selection = &selection{hit.BackendNodeID, choices}
	return nil
}

func (d *driver) focusChoice(ctx context.Context) (string, error) {
	_, err := chromedp.Call(ctx, dom.Focus, dom.FocusParams{BackendNodeID: d.selection.id})
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString("select_option index:")
	for i, item := range d.selection.options {
		if !item.disabled {
			fmt.Fprintf(&b, "\n%d. %s", i, item.label)
		}
		if b.Len() > 4096 {
			break
		}
	}
	return b.String(), nil
}

func (d *driver) validateChoice(ctx context.Context, i int) error {
	target := d.selection
	if target == nil || i < 0 || i >= len(target.options) || target.options[i].disabled {
		return errors.New("browser: click a select and choose an enabled option")
	}
	now, err := readOptions(ctx, target.id)
	if err != nil || !slices.Equal(now, target.options) {
		return anewhand.ErrStale
	}
	for j, opt := range now {
		if j != i && opt.value == now[i].value {
			return errors.New("browser: ambiguous option value")
		}
	}
	return nil
}

func (d *driver) choose(ctx context.Context, i int) (string, error) {
	choice := d.selection
	d.selection = nil
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	nodes, err := chromedp.Run(ctx, chromedp.Nodes(chromedp.CSSAll("select")))
	if err != nil {
		return "", fmt.Errorf("find select: %w", err)
	}
	pos := slices.IndexFunc(nodes, func(n *chromedp.Node) bool { return n.BackendNodeID == choice.id })
	if pos < 0 {
		return "", anewhand.ErrStale
	}
	id := chromedp.NodeIDs{nodes[pos].NodeID}
	if err := chromedp.Do(ctx, chromedp.SetValue(id, choice.options[i].value)); err != nil {
		return "", err
	}
	index, err := chromedp.Run(ctx, chromedp.JavascriptAttribute[int](id, "selectedIndex"))
	if err != nil || index != i {
		return "", errors.New("browser: option selection not confirmed")
	}
	return "Selected: " + choice.options[i].label, nil
}
