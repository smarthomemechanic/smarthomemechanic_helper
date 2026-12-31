package main

import (
	"context"
	"net"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

const haService = "_home-assistant._tcp.local."

type found struct{ Name, Version, Address string }

// discover asks the network for Home Assistant over mDNS, on every interface.
func discover(ctx context.Context, wait time.Duration) []found {
	query := dnsmessage.Message{Questions: []dnsmessage.Question{{
		Name: dnsmessage.MustNewName(haService), Type: dnsmessage.TypePTR,
		Class: dnsmessage.ClassINET | 1<<15, // Ask for the answer to be sent straight back.
	}}}
	packet, err := query.Pack()
	if err != nil {
		return nil
	}
	results := make(chan found, 64)
	interfaces, _ := net.Interfaces()
	open := 0
	for _, network := range interfaces {
		if network.Flags&net.FlagUp == 0 || network.Flags&net.FlagLoopback != 0 {
			continue
		}
		addresses, _ := network.Addrs()
		for _, address := range addresses {
			ip, ok := address.(*net.IPNet)
			if !ok || ip.IP.To4() == nil {
				continue
			}
			connection, err := net.ListenUDP("udp4", &net.UDPAddr{IP: ip.IP})
			if err != nil {
				continue
			}
			open++
			go func() {
				defer connection.Close()
				connection.SetDeadline(time.Now().Add(wait))
				group := &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: 5353}
				connection.WriteToUDP(packet, group)
				time.AfterFunc(wait/3, func() { connection.WriteToUDP(packet, group) })
				buffer := make([]byte, 9000)
				for {
					size, sender, err := connection.ReadFromUDP(buffer)
					if err != nil {
						return
					}
					if item, ok := parseAnswer(buffer[:size], sender.IP); ok {
						select {
						case results <- item:
						default:
						}
					}
				}
			}()
		}
	}
	unique := map[string]found{}
	if open > 0 {
		timer := time.After(wait)
	collect:
		for {
			select {
			case item := <-results:
				unique[item.Address] = item
			case <-timer:
				break collect
			case <-ctx.Done():
				break collect
			}
		}
	}
	list := make([]found, 0, len(unique))
	for _, item := range unique {
		list = append(list, item)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Address < list[j].Address })
	return list
}

func parseAnswer(packet []byte, sender net.IP) (found, bool) {
	var message dnsmessage.Message
	if message.Unpack(packet) != nil || !message.Response {
		return found{}, false
	}
	item, port := found{}, 0
	for _, record := range append(message.Answers, message.Additionals...) {
		name := record.Header.Name.String()
		if !strings.HasSuffix(name, haService) {
			continue
		}
		switch body := record.Body.(type) {
		case *dnsmessage.SRVResource:
			port = int(body.Port)
		case *dnsmessage.TXTResource:
			for _, text := range body.TXT {
				key, value, _ := strings.Cut(text, "=")
				switch key {
				case "location_name":
					item.Name = clean(value)
				case "version":
					item.Version = clean(value)
				}
			}
		}
	}
	if port == 0 {
		return found{}, false
	}
	// The sender's address, not one from the packet: it is the one that answers.
	item.Address = net.JoinHostPort(sender.String(), strconv.Itoa(port))
	return item, true
}

// clean keeps text from the network from writing control codes to the terminal.
func clean(text string) string {
	return strings.Map(func(r rune) rune {
		if r < 32 || r == 127 || (r >= 128 && r < 160) {
			return -1
		}
		return r
	}, text)
}
