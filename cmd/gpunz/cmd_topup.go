package main

import (
	"fmt"
	"io"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"rsc.io/qr"
)

var topupAmountRe = regexp.MustCompile(`^\d{1,7}$`)

// cmdTopup prepares a link. The user chooses a method and confirms payment on the site.
func cmdTopup(a *app, args []string) error {
	fs := a.flagSet("topup")
	var currencies multiFlag
	fs.Var(&currencies, "currency", "currency of the requested amount (RUB or USD)")
	noBrowser := fs.Bool("no-browser", false, "print the link and the QR code without opening a browser")
	noQR := fs.Bool("no-qr", false, "do not draw the QR code")
	rest, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(rest) > 1 || (len(currencies) != 0 && len(rest) != 1) {
		return usageErr("%s", a.tr("usage: gpunz topup [AMOUNT --currency RUB|USD]", "использование: gpunz topup [СУММА --currency RUB|USD]"))
	}
	amount := 0
	if len(rest) == 1 {
		raw := strings.TrimSpace(rest[0])
		amount, err = strconv.Atoi(raw)
		if err != nil || amount <= 0 || !topupAmountRe.MatchString(raw) {
			return usageErr("%s", a.tr("Use a positive whole amount, e.g. 500", "Укажите положительную целую сумму, например 500"))
		}
	}
	currency := ""
	if len(currencies) != 0 {
		currency = strings.ToUpper(strings.TrimSpace(currencies[0]))
		if len(currencies) != 1 || (currency != "RUB" && currency != "USD") {
			return usageErr("%s", a.tr("Specify exactly one currency, RUB or USD", "Укажите одну валюту, RUB или USD"))
		}
		// Mirror the site's whole-unit limits so a small amount cannot silently increase.
		minimum, maximum := 100, 500000
		if currency == "USD" {
			minimum, maximum = 2, 6000
		}
		if amount < minimum || amount > maximum {
			return usageErr(a.tr("Enter an amount from %d to %d %s", "Укажите сумму от %d до %d %s"), minimum, maximum, currency)
		}
	}
	link := topupURL(a.apiBase, a.ru, amount, currency)

	if currency != "" {
		fmt.Fprintf(a.stdout, a.tr("Requested amount: %s\n", "Сумма пополнения: %s\n"), a.p.bold(fmt.Sprintf("%d %s", amount, currency)))
		fmt.Fprintln(a.stdout, a.tr("The site fills in this amount only if the displayed currency matches.", "Сайт подставит сумму, только если валюта в кабинете совпадает."))
	} else if amount > 0 {
		fmt.Fprintln(a.stdout, a.tr("Specify the currency with --currency RUB or --currency USD to prefill the amount. This link opens the balance page without an amount.", "Укажите валюту через --currency RUB или --currency USD для подстановки суммы. Эта ссылка откроет баланс без суммы."))
	}
	fmt.Fprintln(a.stdout, a.tr("Review the amount and confirm payment on the site.", "Проверьте сумму и подтвердите оплату на сайте."))
	if !*noQR && !a.g.json {
		fmt.Fprintln(a.stdout, a.tr("Scan with your phone camera:", "Отсканируйте камерой телефона:"))
		if err := writeQR(a.stdout, link, a.p.on); err != nil {
			fmt.Fprintln(a.stderr, a.tr("cannot draw the QR code:", "не удалось нарисовать QR-код:"), err)
		}
	}
	fmt.Fprintln(a.stdout, a.tr("Or open:", "Или откройте:"), link)
	if !*noBrowser {
		if err := a.openURL(link); err == nil {
			fmt.Fprintln(a.stdout, a.tr("Opened the top-up page in your browser.", "Страница пополнения открыта в браузере."))
		}
	}
	fmt.Fprintln(a.stdout, a.tr("Check the balance afterwards: gpunz balance", "Проверить баланс после оплаты: gpunz balance"))
	return nil
}

// A link or QR code may be opened in another account. Never derive currency from the locale.
func topupURL(apiBase string, ru bool, amount int, currency string) string {
	origin := "https://gpu.nz"
	if u, err := url.Parse(apiBase); err == nil && u.Scheme != "" && u.Host != "" {
		origin = u.Scheme + "://" + u.Host
	}
	path := "/console/billing"
	if !ru {
		path = "/en" + path
	}
	if amount > 0 && (currency == "RUB" || currency == "USD") {
		return origin + path + "?topup=" + strconv.Itoa(amount) + "&currency=" + currency
	}
	return origin + path
}

// writeQR draws text as a QR code with half-block characters, two modules per character row. With colour it paints
// dark modules black on white, so it scans on light and dark terminals alike; without colour the light modules are
// full blocks, which suits the usual dark terminal.
func writeQR(w io.Writer, text string, color bool) error {
	code, err := qr.Encode(text, qr.M)
	if err != nil {
		return err
	}
	const quiet = 3
	n := code.Size
	dark := func(x, y int) bool {
		if x < 0 || y < 0 || x >= n || y >= n {
			return false
		}
		return code.Black(x, y)
	}
	var b strings.Builder
	for y := -quiet; y < n+quiet; y += 2 {
		b.WriteString("  ")
		for x := -quiet; x < n+quiet; x++ {
			top, bottom := dark(x, y), dark(x, y+1)
			if color {
				// upper half in the foreground colour, lower half in the background colour
				fg, bg := 97, 107
				if top {
					fg = 30
				}
				if bottom {
					bg = 40
				}
				fmt.Fprintf(&b, "\x1b[%d;%dm▀", fg, bg)
				continue
			}
			switch {
			case !top && !bottom:
				b.WriteString("█")
			case !top:
				b.WriteString("▀")
			case !bottom:
				b.WriteString("▄")
			default:
				b.WriteString(" ")
			}
		}
		if color {
			b.WriteString("\x1b[0m")
		}
		b.WriteString("\n")
	}
	_, err = io.WriteString(w, b.String())
	return err
}
