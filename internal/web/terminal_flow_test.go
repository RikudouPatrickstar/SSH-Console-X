package web

import (
	"testing"
	"time"
)

func TestTerminalOutputFlowBackpressure(t *testing.T) {
	flow := newTerminalOutputFlow(10)
	if !flow.acquire(8) {
		t.Fatal("额度充足时应允许获取输出额度")
	}
	acquired := make(chan bool, 1)
	go func() {
		acquired <- flow.acquire(5)
	}()
	select {
	case <-acquired:
		t.Fatal("超出上限时应等待浏览器确认")
	case <-time.After(30 * time.Millisecond):
	}
	flow.ack(4)
	select {
	case ok := <-acquired:
		if !ok {
			t.Fatal("释放额度后应允许继续输出")
		}
	case <-time.After(time.Second):
		t.Fatal("浏览器确认后应唤醒等待中的输出")
	}
	// 超额确认不应导致 pending 变成负数。
	flow.ack(100)
	if !flow.acquire(10) {
		t.Fatal("确认后应可重新使用全部额度")
	}
	waiting := make(chan bool, 1)
	go func() {
		waiting <- flow.acquire(1)
	}()
	flow.close()
	select {
	case ok := <-waiting:
		if ok {
			t.Fatal("流控关闭后不应再允许输出")
		}
	case <-time.After(time.Second):
		t.Fatal("流控关闭后应唤醒等待中的输出")
	}
}
