#!/bin/bash
# commands=(
#     "go run main.go -n 0 -N 4 -s 0 -S 1"
#     "go run main.go -n 1 -N 4 -s 0 -S 1" 
#     "go run main.go -n 2 -N 4 -s 0 -S 1"
#     "go run main.go -n 3 -N 4 -s 0 -S 1"
#     "go run main.go -c -N 4 -S 1"
# )
# for ((i=1; i<=${#commands[@]}; i++)); do
#   process_name="command_$i"
#   if [ -f "${process_name}.pid" ]; then
#     pid=$(cat "${process_name}.pid")
#     kill -9 $pid
#     echo "Killed process $pid"
#   else
#     echo "No PID file for process $i"
#   fi
# done
# 要杀掉的端口列表
ports=(32217 32227 32237 32247 38800)

for port in "${ports[@]}"; do
    pid=$(lsof -ti:$port)  # 查找监听该端口的进程PID
    if [ -n "$pid" ]; then
        echo "Killing process on port $port (PID: $pid)"
        kill -9 $pid
    else
        echo "No process found on port $port"
    fi
done