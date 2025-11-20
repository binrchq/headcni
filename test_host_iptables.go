package main

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
)

func main() {
	fmt.Println("=== CNI 插件主机 iptables 权限测试 ===")
	
	// 1. 检查运行环境
	fmt.Println("1. 环境检查:")
	fmt.Printf("   PID: %d\n", os.Getpid())
	fmt.Printf("   UID: %d\n", os.Getuid())
	fmt.Printf("   GID: %d\n", os.Getgid())
	
	// 检查是否在容器中
	if _, err := os.Stat("/.dockerenv"); err == nil {
		fmt.Println("   Docker 环境: 是")
	} else {
		fmt.Println("   Docker 环境: 否")
	}
	
	// 2. 测试 iptables 命令权限
	fmt.Println("\n2. iptables 命令测试:")
	
	// 测试读取权限
	cmd := exec.Command("iptables", "-t", "nat", "-L", "POSTROUTING", "-n")
	output, err := cmd.Output()
	if err != nil {
		fmt.Printf("   ❌ 读取 iptables 规则失败: %v\n", err)
	} else {
		lines := strings.Split(string(output), "\n")
		fmt.Printf("   ✅ 读取 iptables 规则成功，共 %d 行\n", len(lines))
	}
	
	// 3. 测试添加规则权限
	fmt.Println("\n3. 添加规则测试:")
	testRule := "iptables -t nat -A POSTROUTING -s 192.168.99.0/24 -j MASQUERADE"
	fmt.Printf("   测试规则: %s\n", testRule)
	
	// 先检查规则是否存在
	checkCmd := exec.Command("iptables", "-t", "nat", "-C", "POSTROUTING", "-s", "192.168.99.0/24", "-j", "MASQUERADE")
	if err := checkCmd.Run(); err == nil {
		fmt.Println("   ℹ️  测试规则已存在，跳过添加")
	} else {
		// 尝试添加规则
		addCmd := exec.Command("iptables", "-t", "nat", "-A", "POSTROUTING", "-s", "192.168.99.0/24", "-j", "MASQUERADE")
		if err := addCmd.Run(); err != nil {
			fmt.Printf("   ❌ 添加规则失败: %v\n", err)
		} else {
			fmt.Println("   ✅ 添加规则成功")
			
			// 清理测试规则
			delCmd := exec.Command("iptables", "-t", "nat", "-D", "POSTROUTING", "-s", "192.168.99.0/24", "-j", "MASQUERADE")
			if err := delCmd.Run(); err != nil {
				fmt.Printf("   ⚠️  清理测试规则失败: %v\n", err)
			} else {
				fmt.Println("   ✅ 清理测试规则成功")
			}
		}
	}
	
	// 4. 检查网络命名空间
	fmt.Println("\n4. 网络命名空间检查:")
	nsCmd := exec.Command("ip", "netns", "list")
	nsOutput, err := nsCmd.Output()
	if err != nil {
		fmt.Printf("   ❌ 检查网络命名空间失败: %v\n", err)
	} else {
		nsLines := strings.Split(string(nsOutput), "\n")
		fmt.Printf("   ✅ 网络命名空间检查成功，共 %d 个命名空间\n", len(nsLines))
	}
	
	// 5. 检查当前网络接口
	fmt.Println("\n5. 网络接口检查:")
	ifCmd := exec.Command("ip", "link", "show")
	ifOutput, err := ifCmd.Output()
	if err != nil {
		fmt.Printf("   ❌ 检查网络接口失败: %v\n", err)
	} else {
		ifLines := strings.Split(string(ifOutput), "\n")
		fmt.Printf("   ✅ 网络接口检查成功，共 %d 行\n", len(ifLines))
	}
	
	fmt.Println("\n=== 测试完成 ===")
}