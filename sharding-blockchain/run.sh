#!/bin/bash

# 定义命令列表
commands=(
    "go run main.go -n 0 -N 4 -s 0 -S 1"
    "go run main.go -n 1 -N 4 -s 0 -S 1" 
    "go run main.go -n 2 -N 4 -s 0 -S 1"
    "go run main.go -n 3 -N 4 -s 0 -S 1"
    "go run main.go -c -N 4 -S 1"
)

# 循环执行命令并将输出导出到对应的日志文件
for ((i=0; i<${#commands[@]}; i++)); do
  command="${commands[$i]}"
  log_file="$((i+1)).log"
  process_name="command_$((i+1))"
  nohup $command > "$log_file" 2>&1 & echo $! > "${process_name}.pid"
done

echo "所有命令已启动并在后台运行。"