package ussdgateway

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

func normalizePaymentPhone(value string) string {
	phone := strings.TrimPrefix(strings.TrimSpace(value), "+")
	if len(phone) == 10 && phone[0] == '0' {
		phone = "260" + phone[1:]
	}
	if phoneNumber.MatchString(phone) {
		return phone
	}
	return ""
}
func paymentContactScreen(c *session, caller string) string {
	name := "Repay loan"
	if c.hobbyPayerPhone == caller && strings.HasPrefix(c.hobbyWelcome, "Welcome ") && c.hobbyWelcome != "Welcome to MightyFin" {
		name = c.hobbyWelcome
	}
	if c.hobbyPayerName != "" {
		name = "Repay loan\n" + c.hobbyPayerName
	}
	return "CON " + name + "\nPayment number +" + c.hobbyPayerPhone + "\n1 Confirm\n2 Enter phone number\n* Previous\n# Main"
}
func (s *Server) paymentContact(ctx context.Context, c *session, caller, input string) string {
	if c.hobbyBorrowerPhone != "" {
		return s.repaymentPayer(ctx, c, caller, input)
	}
	if input == "#" || input == "0" || (input == "*" && c.last == "payment-contact") {
		c.last = "home"
		return hobbyHome(c)
	}
	if c.last == "payment-contact-number" {
		if input == "*" {
			c.last = "payment-contact"
			return paymentContactScreen(c, caller)
		}
		phone := normalizePaymentPhone(input)
		if phone == "" {
			return "CON Enter a valid mobile-money number, e.g. 0970000001.\n* Previous\n# Main"
		}
		c.hobbyPayerPhone = phone
		s.lookupPayerName(ctx, c)
		c.last = "payment-contact"
		return paymentContactScreen(c, caller)
	}
	if input == "2" {
		c.last = "payment-contact-number"
		return "CON Enter the mobile-money number to collect payment from.\n* Previous\n# Main"
	}
	if input != "1" {
		return paymentContactScreen(c, caller)
	}
	c.last = "payment"
	c.hobbyPaymentPath = "3"
	c.payPage = 0
	c.payLoans = nil
	return s.hobbitonLoanScreen(ctx, c, caller)
}
func maskedLoan(id int64) string {
	label := strconv.FormatInt(id, 10)
	if len(label) > 6 {
		label = label[len(label)-6:]
	}
	return label
}
func repaymentLoanList(c *session) string {
	text := "CON Select loan"
	for i := c.payPage * 3; i < len(c.payLoans) && i < c.payPage*3+3; i++ {
		loan := c.payLoans[i]
		text += "\n" + strconv.Itoa(i-c.payPage*3+1) + " ..." + maskedLoan(loan.ID)
		if amount, ok := paymentDisplayAmount(loan.Due); ok {
			label := "Due"
			if loan.DueLabel == "Next" {
				label = "Next"
			}
			text += " " + label + " K" + amount
		} else if amount, ok := paymentDisplayAmount(loan.Outstanding); ok {
			text += " Bal K" + amount
		}
	}
	if (c.payPage+1)*3 < len(c.payLoans) {
		text += "\n4 More"
	}
	if c.payPage > 0 {
		text += "\n5 Previous page"
	}
	return text + "\n* Previous\n# Main"
}
func (s *Server) hobbitonLoanScreen(ctx context.Context, c *session, caller string) string {
	if !strings.Contains(c.hobbyPaymentPath, "*") {
		borrower := caller
		if c.hobbyPaymentPath == "3" && c.hobbyBorrowerPhone != "" {
			borrower = c.hobbyBorrowerPhone
		}
		loans, err := s.Payments.Loans(ctx, borrower, c.hobbyPaymentPath == "4")
		if err != nil {
			if safe, ok := err.(interface{ CustomerText() string }); ok {
				return "END " + safe.CustomerText()
			}
			return "END Payment options are unavailable. Please contact your loan officer."
		}
		if len(loans) > 30 {
			return "END Payment options are unavailable. Please contact your loan officer."
		}
		if len(loans) == 0 {
			if c.hobbyPaymentPath == "4" {
				return "END No payment request was found for your loans on this channel."
			}
			return "END You have no pending loan to pay back."
		}
		for _, loan := range loans {
			if loan.ID <= 0 {
				return "END Payment options are unavailable."
			}
		}
		c.payLoans = loans
		return repaymentLoanList(c)
	}
	text := s.paymentScreen(ctx, c, c.hobbyPaymentPath, caller, c.hobbySessionID)
	return paymentNavigation(text)
}

// Balances supplied by Nyali can exceed the legacy local adapter's input limit.
func paymentDisplayAmount(value string) (string, bool) {
	n, ok := leadCents(value)
	if !ok || n <= 0 {
		return "", false
	}
	return fmt.Sprintf("%d.%02d", n/100, n%100), true
}

func supportsBorrowerRepayment(p Payments) bool {
	provider, ok := p.(interface{ SupportsBorrowerRepayment() bool })
	return ok && provider.SupportsBorrowerRepayment()
}
func repaymentBorrowerScreen(c *session) string {
	name := ""
	if c.hobbyBorrowerName != "" {
		name = c.hobbyBorrowerName + "\n"
	}
	return "CON Whose loan are you paying?\n" + name + "Borrower number +" + c.hobbyBorrowerPhone + "\n1 Confirm\n2 Enter borrower number\n* Previous\n# Main"
}
func (s *Server) repaymentBorrower(ctx context.Context, c *session, caller, input string) string {
	if input == "#" || input == "0" || (input == "*" && c.last == "payment-borrower") {
		c.last = "home"
		c.hobbyBorrowerPhone = ""
		c.hobbyBorrowerName, c.hobbyPayerName = "", ""
		c.hobbyPaymentPath = ""
		c.payLoans = nil
		return hobbyHome(c)
	}
	if c.last == "payment-borrower-number" {
		if input == "*" {
			c.last = "payment-borrower"
			return repaymentBorrowerScreen(c)
		}
		number := normalizePaymentPhone(input)
		if number == "" {
			return "CON Enter a valid borrower phone number.\n* Previous\n# Main"
		}
		c.hobbyBorrowerPhone = number
		s.lookupBorrowerName(ctx, c)
		c.hobbyPayerPhone = caller
		c.hobbyPayerName = ""
		c.payLoans = nil
		c.hobbyPaymentPath = "3"
		c.payPage = 0
		c.last = "payment-borrower"
		return repaymentBorrowerScreen(c)
	}
	if input == "2" {
		c.last = "payment-borrower-number"
		return "CON Enter the borrower phone number linked to the loan.\n* Previous\n# Main"
	}
	if input != "1" {
		return repaymentBorrowerScreen(c)
	}
	c.last = "payment"
	c.hobbyPaymentPath = "3"
	c.payLoans = nil
	c.payPage = 0
	return s.hobbitonLoanScreen(ctx, c, caller)
}
func (s *Server) repaymentPayer(ctx context.Context, c *session, caller, input string) string {
	if input == "#" {
		c.last = "home"
		c.hobbyBorrowerPhone = ""
		c.hobbyBorrowerName, c.hobbyPayerName = "", ""
		c.hobbyPaymentPath = ""
		c.payLoans = nil
		return hobbyHome(c)
	}
	if input == "0" {
		return "END Payment cancelled. No new request was submitted."
	}
	if c.last == "payment-contact-number" {
		if input == "*" {
			c.last = "payment-contact"
			return paymentContactScreen(c, caller)
		}
		number := normalizePaymentPhone(input)
		if number == "" {
			return "CON Enter a valid mobile-money number.\n* Previous\n# Main"
		}
		c.hobbyPayerPhone = number
		s.lookupPayerName(ctx, c)
		c.last = "payment-contact"
		return paymentContactScreen(c, caller)
	}
	if input == "*" {
		parts := strings.Split(c.hobbyPaymentPath, "*")
		if len(parts) != 3 {
			return "END Payment session is unavailable. Please dial again."
		}
		c.hobbyPaymentPath = strings.Join(parts[:2], "*")
		c.last = "payment"
		return s.hobbitonLoanScreen(ctx, c, caller)
	}
	if input == "2" {
		c.last = "payment-contact-number"
		return "CON Enter the mobile-money number to collect payment from.\n* Previous\n# Main"
	}
	if input != "1" {
		return paymentContactScreen(c, caller)
	}
	c.last = "payment"
	response := s.hobbitonLoanScreen(ctx, c, caller)
	return response
}

func (s *Server) repaymentName(ctx context.Context, phone string) string {
	source, ok := s.Payments.(interface {
		RepaymentName(context.Context, string) (string, error)
	})
	if !ok {
		return ""
	}
	lookup, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	name, err := source.RepaymentName(lookup, phone)
	if err != nil {
		return ""
	}
	return asciiLabel(strings.Join(strings.Fields(name), " "), 40)
}
func (s *Server) lookupBorrowerName(ctx context.Context, c *session) {
	c.hobbyBorrowerName = s.repaymentName(ctx, c.hobbyBorrowerPhone)
}
func (s *Server) lookupPayerName(ctx context.Context, c *session) {
	c.hobbyPayerName = ""
	if c.hobbyPayerPhone == c.hobbyBorrowerPhone && c.hobbyBorrowerName != "" {
		c.hobbyPayerName = c.hobbyBorrowerName
		return
	}
	c.hobbyPayerName = s.repaymentName(ctx, c.hobbyPayerPhone)
}
